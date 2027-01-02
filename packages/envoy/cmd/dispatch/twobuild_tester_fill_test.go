//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fillIssues, fillDocsOfIssue, fillAsksOfIssue = 10, 40, 4
	fillClients, fillEditors                     = 12, 4
)

var fillKeyColumns = map[string][]string{
	"agreements":        {"project_key", "owner", "parties"},
	"artifact_versions": {"project_key", "owner", "parties"},
	"artifacts":         {"subject_project", "owner", "parties"},
	"asks":              {"project_key"},
	"comments":          {"project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties"},
	"decision_keeps":    {"project_key", "owner", "parties"},
	"definitions":       {"subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties"},
	"document_blocks":   {"project_key", "owner", "parties"},
	"events":            {"subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties"},
	"graph_tuples":      {"project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties"},
	"messages":          {"project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties"},
}

type fillDoc struct {
	issue, id, name string
	note            int
	sums            map[string]string
}

type fillSample struct {
	kind  string
	began time.Time
	took  time.Duration
	err   string
}

type fillWorld struct {
	b       *twoBuilds
	project string
	issues  []string
	docs    []*fillDoc
	asks    []answeredAsk
	log     agreementLog
	old     map[string]agreementLog
	oldDocs map[string]map[string]*fillDoc
	people  []string

	mu      sync.Mutex
	samples []fillSample
}

func (w *fillWorld) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.b.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%.200s: %v", sql, err)
	}
}

func fillRead[T any](t *testing.T, w *fillWorld, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := w.b.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%.200s: %v", sql, err)
	}
	return value
}

func (w *fillWorld) note(kind string, began time.Time, err error) {
	sample := fillSample{kind: kind, began: began, took: time.Since(began)}
	if err != nil {
		sample.err = err.Error()
	}
	w.mu.Lock()
	w.samples = append(w.samples, sample)
	w.mu.Unlock()
}

func fillTogether(n int, run func(n int) error) error {
	errs := make([]error, n)
	var all sync.WaitGroup
	for i := range n {
		all.Go(func() { errs[i] = run(i) })
	}
	all.Wait()
	return errors.Join(errs...)
}

func (w *fillWorld) upload(p *dispatchProcess, doc *fillDoc) error {
	content := fmt.Sprintf(":::decision{#%sa}\nThe lane of %sa is alpha.\n:::\n\n:::decision{#%sb}\nThe lane of %sb is alpha.\n:::\n\nThe note of %s is n0.\n",
		doc.name, doc.name, doc.name, doc.name, doc.name)
	body, _ := json.Marshal(map[string]any{"name": doc.name + ".md", "content": content, "actor": map[string]string{"kind": "session", "id": keepsSession}})
	answer, err := p.trySend(http.MethodPost, "/api/v1/issues/"+doc.issue+"/artifacts", string(body), agentBearer())
	if err != nil {
		return err
	}
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &created) != nil || created.Artifact.ID == "" {
		return fmt.Errorf("upload of %s: %s", doc.name, answer)
	}
	doc.id = created.Artifact.ID
	return nil
}

func (w *fillWorld) edit(p *dispatchProcess, doc *fillDoc) error {
	from, to := fmt.Sprintf("The note of %s is n%d.", doc.name, doc.note), fmt.Sprintf("The note of %s is n%d.", doc.name, doc.note+1)
	body, _ := json.Marshal(map[string]any{"actor": seedSession(keepsSession), "ops": []map[string]string{{"op": "replace", "find": from, "with": to}}})
	answer, err := p.trySend(http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", string(body), agentBearer())
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("edit of %s: %s", doc.name, answer)
	}
	doc.note++
	return nil
}

func (w *fillWorld) scene(doc *fillDoc) *agreementScene {
	return &agreementScene{b: w.b, issue: doc.issue, document: doc.id, sums: doc.sums}
}

func (w *fillWorld) keyOf(by agreer, doc *fillDoc, block string) agreementKey {
	return agreementKey{by.login, "the decision " + block + " of " + doc.id, doc.sums[block]}
}

func newFillWorld(t *testing.T, b *twoBuilds) *fillWorld {
	t.Helper()
	return newFillWorldOn(t, b, b.startCurrent)
}

func newFillWorldOn(t *testing.T, b *twoBuilds, start func(*testing.T, map[string]string) *dispatchProcess) *fillWorld {
	t.Helper()
	w := &fillWorld{b: b, log: agreementLog{}, old: map[string]agreementLog{}, oldDocs: map[string]map[string]*fillDoc{}}
	began := time.Now()
	p := start(t, fillQuick("tester seed"))
	for n := range fillIssues {
		project := uniqueProjectKey(t, "FIL")
		p.createProject(t, project, fmt.Sprintf("The fill %d", n))
		issue, _ := p.createIssueIn(t, project, fmt.Sprintf("What people agree with %d", n), "A spec.\n")
		w.issues = append(w.issues, issue)
		for d := range fillDocsOfIssue {
			w.docs = append(w.docs, &fillDoc{issue: issue, name: fmt.Sprintf("i%dd%d", n, d), sums: map[string]string{}})
		}
		for q := range fillAsksOfIssue {
			w.asks = append(w.asks, (&agreementScene{b: b, issue: issue}).question(t, p, fmt.Sprintf("Does lane %d of issue %d ship?", q, n)))
		}
	}
	if err := fillTogether(fillIssues, func(n int) error {
		for _, doc := range w.docs[n*fillDocsOfIssue : (n+1)*fillDocsOfIssue] {
			if err := w.upload(p, doc); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d documents and %d questions after %s", len(w.docs), len(w.asks), time.Since(began).Round(time.Second))
	w.readSums(t, p, w.docs)
	first := agreer{login: "first"}
	w.people = append(w.people, first.login)
	logs := make([]agreementLog, fillIssues)
	if err := fillTogether(fillIssues, func(n int) error {
		logs[n] = agreementLog{}
		for _, doc := range w.docs[n*fillDocsOfIssue : (n+1)*fillDocsOfIssue] {
			made, err := w.scene(doc).keep(p, first, doc.name+"a", postKeep)
			if err != nil {
				return err
			}
			logs[n].agree(w.keyOf(first, doc, doc.name+"a"), made)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, log := range logs {
		maps.Copy(w.log, log)
	}
	oldLogs, oldDocs := make([]agreementLog, fillClients), make([]map[string]*fillDoc, fillClients)
	if err := w.agreeEarly(p, oldLogs, oldDocs); err != nil {
		t.Fatal(err)
	}
	for n := range fillClients {
		login := fmt.Sprintf("client%d", n)
		w.old[login], w.oldDocs[login] = oldLogs[n], oldDocs[n]
		maps.Copy(w.log, oldLogs[n])
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		if named := fillRead[int](t, w, `select count(*)::int from key_fills`); named > 150 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the server names %d steps of the key fill", named)
		}
	}
	stop(t, p)
	t.Logf("seeded through the server after %s", time.Since(began).Round(time.Second))
	return w
}

func (w *fillWorld) agreeEarly(p *dispatchProcess, logs []agreementLog, docs []map[string]*fillDoc) error {
	return fillTogether(fillClients, func(n int) error {
		logs[n], docs[n] = agreementLog{}, map[string]*fillDoc{}
		by := agreer{login: fmt.Sprintf("client%d", n)}
		for _, ask := range w.asks {
			if err := markAnswer(p, logs[n], by, ask, true); err != nil {
				return err
			}
		}
		for d := n; d < len(w.docs); d += 3 {
			doc := w.docs[d]
			made, err := w.scene(doc).keep(p, by, doc.name+"b", postKeep)
			if err != nil {
				return err
			}
			logs[n].agree(w.keyOf(by, doc, doc.name+"b"), made)
			docs[n][doc.name+"b"] = doc
		}
		return nil
	})
}

func (w *fillWorld) withoutKeys(login, thing string, doc *fillDoc, ask answeredAsk) string {
	var keyless bool
	var err error
	if doc != nil {
		err = w.b.database.Pool.QueryRow(context.Background(), `select project_key is null and owner is null from agreements where login = $1 and artifact_id = $2 and block_id = $3`, login, doc.id, thing).Scan(&keyless)
	} else {
		err = w.b.database.Pool.QueryRow(context.Background(), `select project_key is null and owner is null from agreements where login = $1 and answer_event_id = $2`, login, ask.event).Scan(&keyless)
	}
	if err == nil && keyless {
		return ", its own row without keys"
	}
	return ""
}

func (w *fillWorld) readSums(t *testing.T, p *dispatchProcess, docs []*fillDoc) {
	t.Helper()
	byIssue := map[string][]*fillDoc{}
	for _, doc := range docs {
		byIssue[doc.issue] = append(byIssue[doc.issue], doc)
	}
	for issue, docs := range byIssue {
		for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
			var read struct {
				Entries []agreedEntry `json:"entries"`
			}
			getJSON(t, p, "/api/v1/issues/"+issue+"/decisions", &read)
			sums := map[string]string{}
			for _, entry := range read.Entries {
				if entry.Document != nil && strings.Contains(entry.Text, "alpha") {
					sums[entry.Document.ArtifactID+entry.Document.BlockID] = entry.TextSHA256
				}
			}
			missing := 0
			for _, doc := range docs {
				for _, block := range []string{doc.name + "a", doc.name + "b"} {
					if doc.sums[block] = sums[doc.id+block]; doc.sums[block] == "" {
						missing++
					}
				}
			}
			if missing == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s lists %d decisions, and %d are missing", issue, len(read.Entries), missing)
			}
		}
	}
}

const fillBulkSum = `select md5(coalesce(string_agg(concat_ws('|', login, ask_id, answer_event_id, answer_at, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session), e'\n' order by id), ''))
	from agreements where login like 'bulk%'`

func (w *fillWorld) bulk(t *testing.T, files, blocks, questions int) string {
	t.Helper()
	began := time.Now()
	tx, err := w.b.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, sql := range []string{
		`create temp table fill_files on commit drop as select gen_random_uuid() as id, n, a.project_key, a.issue_key from generate_series(1, ` + fmt.Sprint(files) + `) n
			join lateral (select project_key, issue_key from artifacts where id = (array['` + strings.Join(w.someDocs(), `','`) + `'])[1 + n % 10]::uuid) a on true`,
		`alter table artifacts disable trigger user`,
		`insert into artifacts (id, project_key, issue_key, slug, name, kind, created_by) select id, project_key, issue_key, 'bulk-' || n, 'bulk-' || n || '.png', 'file', '{"kind":"user","id":"bulk0"}' from fill_files`,
		`alter table artifacts enable trigger user`,
		`alter table agreements disable trigger user`,
		`alter table decision_keeps disable trigger user`,
		`insert into agreements (login, artifact_id, block_id, text_sha256, changed_version, agreed_at)
			select 'bulk' || p, f.id, 'b' || k, encode(sha256(convert_to('b' || k, 'UTF8')), 'hex'), 1, now() - interval '1 day' + p * interval '1 minute' + k * interval '1 second'
			from fill_files f, generate_series(1, ` + fmt.Sprint(blocks) + `) k, generate_series(0, 2) p where f.n <= 300`,
		`insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
			select artifact_id, block_id, text_sha256, changed_version, login, agreed_at from agreements where login = 'bulk2' and artifact_id is not null`,
		`alter table asks disable trigger user`,
		`create temp table fill_asks on commit drop as select gen_random_uuid() as id, n, (array['` + strings.Join(w.issues, `','`) + `'])[1 + n % 10] as issue_key from generate_series(1, ` + fmt.Sprint(questions) + `) n`,
		`insert into asks (id, issue_key, author, question, state, answer) select id, issue_key, '{"kind":"user","id":"bulk0"}', 'Bulk question ' || n || '?', 'answered',
			jsonb_build_object('user', 'bulk0', 'text', 'Yes.', 'at', now()) from fill_asks`,
		`alter table asks enable trigger user`,
		`insert into agreements (login, ask_id, answer_event_id, answer_at, agreed_at) select 'bulk' || p, id, 1000000000 + n, now() - interval '2 days', now() - interval '1 day' from fill_asks, generate_series(0, 1) p`,
		`alter table agreements enable trigger user`,
		`alter table decision_keeps enable trigger user`,
	} {
		if _, err := tx.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%.120s: %v", sql, err)
		}
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range slices.Sorted(maps.Keys(fillKeyColumns)) {
		sets := make([]string, len(fillKeyColumns[table]))
		for n, column := range fillKeyColumns[table] {
			sets[n] = column + " = null"
		}
		if _, err := w.b.database.Pool.Exec(context.Background(), "alter table "+table+" disable trigger user; update "+table+" set "+strings.Join(sets, ", ")+"; alter table "+table+" enable trigger user"); err != nil {
			if slices.Contains([]string{"artifacts", "asks", "agreements", "decision_keeps"}, table) {
				t.Fatalf("take the keys of %s away: %v", table, err)
			}
			t.Logf("the keys of %s stay: %v", table, err)
		}
	}
	t.Logf("the steps before the fill, as the server left them: %s", fillRead[string](t, w, `select format('%s named, %s started, %s done', count(*), count(started_at), count(done_at)) from key_fills`))
	w.exec(t, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0, unsourced = null where done_at is null`)
	t.Logf("the steps that ended before the fill: %s", fillRead[string](t, w, `select coalesce(string_agg(table_name, ', ' order by table_name), '') from key_fills where done_at is not null`))
	w.exec(t, `update key_fills set done_at = now() where table_name = 'search_items' and started_at is null and next_block = 0 and done_at is null`)
	w.exec(t, `create index tester_mixed on agreements (md5(id::text)); cluster agreements using tester_mixed; drop index tester_mixed;
		create index tester_mixed_keeps on decision_keeps (md5(artifact_id::text || block_id)); cluster decision_keeps using tester_mixed_keeps; drop index tester_mixed_keeps`)
	w.exec(t, `vacuum analyze`)
	sizes := fillRead[string](t, w, `select string_agg(format('%s %s rows in %s blocks', c.relname, c.reltuples::bigint, pg_relation_size(c.oid) / 8192), ', ' order by c.relname)
		from pg_class c where c.relname in ('agreements', 'decision_keeps', 'artifacts', 'asks', 'artifact_versions', 'events', 'graph_tuples') and c.relkind in ('r', 'p')`)
	t.Logf("added the bulk rows and took the keys away in %s; %s", time.Since(began).Round(time.Second), sizes)
	keyless := w.keylessRows(t)
	for _, table := range []string{"artifacts", "asks", "agreements", "decision_keeps", "graph_tuples"} {
		if keyless[table] < 5000 {
			t.Errorf("only %d rows of %s are without keys before the fill", keyless[table], table)
		}
	}
	w.logKeyless(t, "before the fill")
	return fillRead[string](t, w, fillBulkSum)
}

func (w *fillWorld) someDocs() []string {
	ids := make([]string, 10)
	for n := range ids {
		ids[n] = w.docs[n*fillDocsOfIssue].id
	}
	return ids
}

func (w *fillWorld) keylessRows(t *testing.T) map[string]int {
	t.Helper()
	counts := map[string]int{}
	old := fillRead[bool](t, w, oldPlacesStand)
	for table, keyless := range map[string]string{"artifacts": "subject_project is null and owner is null", "asks": "project_key is null",
		"agreements": "project_key is null and owner is null", "decision_keeps": "project_key is null and owner is null",
		"graph_tuples": "project_key is null and owner is null", "events": "subject_project is null and owner is null",
		"document_blocks": "project_key is null and owner is null", "comments": "project_key is null and owner is null"} {
		if table != "decision_keeps" || old {
			counts[table] = fillRead[int](t, w, `select count(*)::int from `+table+` where `+keyless)
		}
	}
	return counts
}

func (w *fillWorld) logKeyless(t *testing.T, when string) {
	t.Helper()
	t.Logf("%s, rows without keys: %v", when, w.keylessRows(t))
}

func (w *fillWorld) takeBack(by agreer, doc *fillDoc, block string) error {
	ctx := context.Background()
	return pgx.BeginFunc(ctx, w.b.database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(doc.issue)); err != nil {
			return err
		}
		removed, _, err := agreements.TakeBack(ctx, tx, by.login, agreements.Decision{ArtifactID: doc.id, BlockID: block, TextSHA256: doc.sums[block]}, agreements.Maker{})
		if err == nil && len(removed) == 0 {
			return errors.New("nothing was removed")
		}
		return err
	})
}

type fillLoad struct {
	w       *fillWorld
	stopped chan struct{}
	done    sync.WaitGroup
	logs    []agreementLog
	logins  []string
}

func (w *fillWorld) start(t *testing.T, prefix string, withState func(p *dispatchProcess) bool, servers ...*dispatchProcess) *fillLoad {
	t.Helper()
	load := &fillLoad{w: w, stopped: make(chan struct{})}
	seed := rand.Uint64()
	t.Logf("the seed of %s is %d", prefix, seed)
	going := func() bool {
		select {
		case <-load.stopped:
			return false
		default:
			return true
		}
	}
	for n := range fillClients {
		login := fmt.Sprintf("%s%d", prefix, n)
		agent := (&agreementScene{b: w.b}).agentOf(t, servers[n%len(servers)], login)
		makers, log, random := []agreer{{login: login}, agent}, agreementLog{}, rand.New(rand.NewPCG(seed, uint64(n)))
		maps.Copy(log, w.old[login])
		w.people, load.logs, load.logins = append(w.people, login), append(load.logs, log), append(load.logins, login)
		kept := map[string]*fillDoc{}
		maps.Copy(kept, w.oldDocs[login])
		load.done.Go(func() {
			for going() {
				server, by := servers[random.IntN(len(servers))], makers[random.IntN(2)]
				began, roll := time.Now(), random.IntN(100)
				switch {
				case roll < 45:
					agreed, ask := random.IntN(3) > 0, w.asks[random.IntN(len(w.asks))]
					row := w.withoutKeys(login, "", nil, ask)
					began = time.Now()
					err := markAnswer(server, log, by, ask, agreed)
					w.note(map[bool]string{true: "agree with an answer", false: "take back from an answer"}[agreed]+row, began, err)
				case roll < 85 || len(kept) == 0:
					doc := w.docs[random.IntN(len(w.docs))]
					block, route := doc.name+string(rune('a'+random.IntN(2))), postKeep
					if by.token == "" && withState(server) {
						route = agreementRoute(random.IntN(2))
					}
					row := w.withoutKeys(login, block, doc, answeredAsk{})
					began = time.Now()
					made, err := w.scene(doc).keep(server, by, block, route)
					w.note("agree with a decision"+row, began, err)
					if err == nil {
						log.agree(w.keyOf(by, doc, block), made)
						kept[block] = doc
					}
				default:
					blocks := slices.Sorted(maps.Keys(kept))
					block := blocks[random.IntN(len(blocks))]
					doc := kept[block]
					row := w.withoutKeys(login, block, doc, answeredAsk{})
					began = time.Now()
					err := w.takeBack(makers[0], doc, block)
					w.note("take back from a decision (store)"+row, began, err)
					if err == nil {
						log.takeBack(makers[0], "the decision "+block+" of "+doc.id)
						delete(kept, block)
					}
				}
				time.Sleep(30 * time.Millisecond)
			}
		})
	}
	for n := range fillEditors {
		var own []*fillDoc
		for d := n; d < len(w.docs); d += fillEditors {
			own = append(own, w.docs[d])
		}
		load.done.Go(func() {
			for at := 0; going(); at++ {
				doc, server := own[at%len(own)], servers[at%len(servers)]
				var keyless bool
				if err := w.b.database.Pool.QueryRow(context.Background(), `select subject_project is null and owner is null from artifacts where id = $1`, doc.id).Scan(&keyless); err != nil {
					w.note("read a document's keys", time.Now(), err)
				}
				began := time.Now()
				err := w.edit(server, doc)
				kind := "edit a document with keys"
				if keyless {
					kind = "edit a document without keys"
				}
				w.note(kind, began, err)
				if at%20 == 19 {
					fresh := &fillDoc{issue: doc.issue, name: fmt.Sprintf("x%s%dn%d", prefix, n, at)}
					began = time.Now()
					w.note("upload a document", began, w.upload(server, fresh))
				}
				if !keyless {
					time.Sleep(150 * time.Millisecond)
				}
			}
		})
	}
	return load
}

func (l *fillLoad) end() {
	close(l.stopped)
	l.done.Wait()
	for n, log := range l.logs {
		maps.DeleteFunc(l.w.log, func(key agreementKey, _ agreementRow) bool { return key.login == l.logins[n] })
		maps.Copy(l.w.log, log)
	}
}

func (w *fillWorld) report(t *testing.T, name string, from, to time.Time) (refused, slow int) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	type group struct {
		took          []time.Duration
		refused, slow int
		errs          []string
	}
	groups := map[string]*group{}
	for _, sample := range w.samples {
		if sample.began.Before(from) || !sample.began.Before(to) {
			continue
		}
		g := groups[sample.kind]
		if g == nil {
			g = &group{}
			groups[sample.kind] = g
		}
		g.took = append(g.took, sample.took)
		if sample.took > 3*time.Second {
			g.slow++
			slow++
		}
		if sample.err != "" {
			g.refused++
			refused++
			if len(g.errs) < 3 {
				g.errs = append(g.errs, fmt.Sprintf("%s after %s: %.400s", sample.began.Format("15:04:05.000"), sample.took, sample.err))
			}
		}
	}
	var out strings.Builder
	for _, kind := range slices.Sorted(maps.Keys(groups)) {
		g := groups[kind]
		slices.Sort(g.took)
		at := func(share float64) time.Duration {
			return g.took[int(share*float64(len(g.took)-1))].Round(time.Millisecond)
		}
		fmt.Fprintf(&out, "\n  %-60s %6d writes, %d refused, %d over 3 s, median %s, 99%% %s, longest %s", kind, len(g.took), g.refused, g.slow, at(0.5), at(0.99), at(1))
		for _, err := range g.errs {
			fmt.Fprintf(&out, "\n      %s", err)
		}
	}
	t.Logf("%s (%s):%s", name, to.Sub(from).Round(100*time.Millisecond), out.String())
	return refused, slow
}

const fillOpenSteps = `select count(*)::int from key_fills where done_at is null`

func (w *fillWorld) fillState(t *testing.T) string {
	t.Helper()
	return fillRead[string](t, w, `select format('paused %s, stopped because "%s", waits for "%s", last repair "%s", open steps %s, going: %s', paused, stopped_because, waits_for, last_repair,
		(select count(*) from key_fills where done_at is null), (select string_agg(table_name || ' at block ' || next_block, ', ') from key_fills where started_at is not null and done_at is null)) from key_fill_control`)
}

func (w *fillWorld) awaitFill(t *testing.T, limit time.Duration) bool {
	t.Helper()
	last := ""
	for deadline := time.Now().Add(limit); ; time.Sleep(300 * time.Millisecond) {
		open := fillRead[int](t, w, fillOpenSteps)
		if named := fillRead[int](t, w, `select count(*)::int from key_fills`); open == 0 && named > 150 {
			return true
		}
		control := fillRead[string](t, w, `select format('paused %s, stopped because "%s", waits for "%s"', paused, stopped_because, waits_for) from key_fill_control`)
		if control != last {
			t.Logf("%s: the control row says %s", time.Now().Format("15:04:05.000"), control)
			last = control
		}
		if stopped := fillRead[string](t, w, `select coalesce(stopped_because, '') from key_fill_control`); stopped != "" || time.Now().After(deadline) {
			t.Errorf("FAULT: the fill has not ended within %s: %s", limit, w.fillState(t))
			return false
		}
	}
}

var fillLogLine = regexp.MustCompile(`deadlock detected|SQLSTATE (40P01|55P03|57014)|goes on without|key fill failed|stopped itself|panic:|"severity":"(ERROR|CRITICAL)"`)

func (w *fillWorld) readLogs(t *testing.T, servers map[string]*dispatchProcess) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		found, fills := []string{}, 0
		byLevel := map[string]int{}
		for line := range strings.Lines(servers[name].Output.String()) {
			if strings.Contains(line, "dispatch: key fill") {
				fills++
			}
			if strings.Contains(line, `"severity":"ERROR"`) {
				byLevel["error"]++
				if byLevel["error"] <= 5 {
					t.Logf("%s, an error line: %.600s", name, line)
				}
			}
			if fillLogLine.MatchString(line) {
				found = append(found, line)
			}
		}
		t.Logf("%s: %d lines of the key fill, %d error lines, %d lines of a deadlock, a timeout or a stopped step", name, fills, byLevel["error"], len(found))
		for n, line := range found {
			if n < 12 {
				t.Logf("  %.700s", line)
			}
		}
	}
}

func (w *fillWorld) checkEnd(t *testing.T, when, bulk string, servers ...*dispatchProcess) {
	t.Helper()
	if apart := w.log.apart(testerReadAgreements(t, w.b.database, storedAgreementRows+` where login not like 'bulk%'`)); apart != "" {
		t.Errorf("FAULT %s: the rows of agreements are not the %d that the writes gave:\n%.3000s", when, len(w.log), apart)
	} else {
		t.Logf("%s: agreements holds the %d live agreements that the writes gave, each with its person, text and time", when, len(w.log))
	}
	old := fillRead[bool](t, w, oldPlacesStand)
	if !old {
		t.Logf("%s: the old places are gone", when)
	} else if apart := fillRead[string](t, w, testerDecisionsApart); apart != "" {
		t.Errorf("FAULT %s: decisions stand apart from their agreements:\n%.3000s", when, apart)
	} else {
		t.Logf("%s: each of the %d rows of decision_keeps equals the newest agreement with its words", when, fillRead[int](t, w, `select count(*)::int from decision_keeps`))
	}
	if old {
		if apart := fillRead[int](t, w, `select count(*)::int from (select login, ask_id, answer_event_id, answer_at, agreed_at from agreements where ask_id is not null
			except select login, ask_id, answer_event_id, answer_at, agreed_at from answer_agreements) x`); apart != 0 {
			t.Errorf("FAULT %s: %d answers are not in answer_agreements", when, apart)
		}
	}
	if now := fillRead[string](t, w, fillBulkSum); now != bulk {
		t.Errorf("FAULT %s: the bulk agreements changed: %s, want %s", when, now, bulk)
	} else {
		t.Logf("%s: the %d bulk agreements are as before the fill", when, fillRead[int](t, w, `select count(*)::int from agreements where login like 'bulk%'`))
	}
	for _, server := range servers {
		shown := 0
		for _, issue := range w.issues {
			var read struct {
				Entries []agreedEntry `json:"entries"`
			}
			getJSON(t, server, "/api/v1/issues/"+issue+"/decisions", &read)
			for _, entry := range read.Entries {
				if entry.Document == nil || strings.HasPrefix(entry.Document.BlockID, "x") {
					continue
				}
				shown++
				want, got := "nobody", "nobody"
				if kept, agreed := w.log.kept("the decision "+entry.Document.BlockID+" of "+entry.Document.ArtifactID, entry.TextSHA256); agreed {
					want = kept.login
				}
				if entry.KeptBy != nil {
					got = *entry.KeptBy
				}
				if got != want {
					t.Errorf("FAULT %s: the %s shows %s as agreed with by %s, want %s", when, w.b.buildName(server), entry.Document.BlockID, got, want)
				}
			}
		}
		for _, login := range w.people {
			want := agreementLog{}
			for key, row := range w.log {
				if key.login == login && key.words == "" {
					if row.tokenID != "" {
						row.tokenID = "named"
					}
					want[key] = row
				}
			}
			if apart := want.apart((&agreementScene{b: w.b}).listed(t, server, login)); apart != "" {
				t.Errorf("FAULT %s: the %s does not list the answers that %s agrees with:\n%.1500s", when, w.b.buildName(server), login, apart)
			}
		}
		t.Logf("%s: the %s shows %d decisions and the answers of %d people as the writes left them", when, w.b.buildName(server), shown, len(w.people))
	}
}

func (w *fillWorld) checkKeys(t *testing.T, when string) {
	t.Helper()
	keyless := w.keylessRows(t)
	t.Logf("%s, rows without keys: %v", when, keyless)
	if keyless["agreements"]+keyless["decision_keeps"] > 0 {
		t.Errorf("FAULT %s: rows without keys: %v", when, keyless)
	}
	if wrong := fillRead[int](t, w, `select (select count(*) from agreements g join artifacts a on a.id = g.artifact_id where g.project_key is distinct from a.project_key)
		+ (select count(*) from decision_keeps k join artifacts a on a.id = k.artifact_id where k.project_key is distinct from a.project_key)
		+ (select count(*) from agreements g join asks q on q.id = g.ask_id where g.project_key is distinct from split_part(q.issue_key, '-', 1))`); wrong != 0 {
		t.Errorf("FAULT %s: %d rows have another project than their document or question", when, wrong)
	}
}

func (w *fillWorld) window(t *testing.T, step string) (from, to time.Time) {
	t.Helper()
	if err := w.b.database.Pool.QueryRow(context.Background(), `select started_at, coalesce(done_at, now()) from key_fills where table_name = $1`, step).Scan(&from, &to); err != nil {
		t.Fatalf("read the window of %s: %v", step, err)
	}
	return from, to
}

func (w *fillWorld) deadlocksAfter(t *testing.T) int64 {
	t.Helper()
	time.Sleep(3 * time.Second)
	return fillRead[int64](t, w, agreementDeadlocks)
}

func fillQuick(name string) map[string]string {
	return map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s", "PGAPPNAME": name}
}

func TestTesterFillAtProductionPace(t *testing.T) {
	t.Parallel()
	fillBesideLiveAgreements(t, 0.25, 2097152)
}

func TestTesterFillAtFullPace(t *testing.T) {
	t.Parallel()
	fillBesideLiveAgreements(t, 1, 1<<40)
}

func fillBesideLiveAgreements(t *testing.T, duty float64, wal int64) {
	t.Helper()
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	w := newFillWorld(t, b)
	bulk := w.bulk(t, 5000, 100, 5000)
	deadlocks := fillRead[int64](t, w, agreementDeadlocks)
	first := b.startCurrent(t, fillQuick("tester first"))
	second := b.startCurrent(t, fillQuick("tester second"))
	w.logKeyless(t, "with both servers up, before the fill")
	logs := map[string]*dispatchProcess{"the first server": first, "the second server": second}
	began := time.Now()
	load := w.start(t, "client", func(*dispatchProcess) bool { return true }, first, second)
	time.Sleep(time.Second)
	opened := time.Now()
	w.exec(t, `update key_fill_control set duty = $1, wal_bytes_per_second = $2, paused = false`, duty, wal)
	ended := w.awaitFill(t, 20*time.Minute)
	filled := time.Now()
	time.Sleep(10 * time.Second)
	load.end()
	over := time.Now()
	refused, slow := w.report(t, "RUN 1, all writes", began, over)
	w.report(t, "RUN 1, before the fill", began, opened)
	w.report(t, "RUN 1, during the fill", opened, filled)
	w.report(t, "RUN 1, after the fill", filled, over)
	for _, step := range []string{"artifacts", "asks", "agreements", "decision_keeps"} {
		if ended {
			from, to := w.window(t, step)
			w.report(t, "RUN 1, during the step "+step, from, to)
		}
	}
	t.Logf("the steps: %s", fillRead[string](t, w, `select string_agg(format('%s %s s, %s filled, stale %s, unsourced %s', table_name, round(extract(epoch from done_at - started_at)::numeric, 1), filled, stale, unsourced), e'\n' order by started_at)
		from key_fills where filled > 0 or done_at - started_at > interval '2 seconds' or table_name in ('agreements', 'decision_keeps', 'graph_tuples')`))
	t.Logf("the fill at duty %v and %d bytes/s took %s; %s", duty, wal, filled.Sub(opened).Round(time.Second), w.fillState(t))
	t.Logf("batches of 64 blocks: %s", fillRead[string](t, w, `select string_agg(format('%s %s', relname, ceil(pg_relation_size(oid) / 524288.0)), ', ' order by relname) from pg_class
		where relname in ('agreements', 'decision_keeps', 'artifacts', 'asks') and relkind = 'r'`))
	w.checkEnd(t, "after run 1", bulk, first, second)
	w.checkKeys(t, "after run 1")
	stop(t, first, second)
	w.readLogs(t, logs)
	found := w.deadlocksAfter(t) - deadlocks
	t.Logf("RUN 1 RESULT: %d writes refused, %d writes over 3 s, %d deadlocks, fill ended %t", refused, slow, found, ended)
	if refused > 0 || slow > 0 || found > 0 || !ended {
		t.Errorf("FAULT run 1: refused %d, slow %d, deadlocks %d, ended %t", refused, slow, found, ended)
	}
}

func TestTesterRollbackInAPausedFill(t *testing.T) {
	t.Parallel()
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	w := newFillWorld(t, b)
	bulk := w.bulk(t, 5000, 100, 5000)
	deadlocks := fillRead[int64](t, w, agreementDeadlocks)
	newer := b.startCurrent(t, fillQuick("tester newer"))
	logs := map[string]*dispatchProcess{"release 1": newer}
	w.exec(t, `update key_fill_control set duty = 1, wal_bytes_per_second = 4194304, paused = false`)
	load := w.start(t, "before", func(*dispatchProcess) bool { return true }, newer)
	began := time.Now()
	for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if fillRead[int](t, w, `select count(*)::int from key_fills where table_name in ('agreements', 'decision_keeps') and started_at is not null`) == 2 {
			w.exec(t, `update key_fill_control set paused = true`)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the two steps have not started: %s", w.fillState(t))
		}
	}
	load.end()
	w.report(t, "RUN 2, the writes of release 1 alone until the pause", began, time.Now())
	t.Logf("RUN 2a: paused, %s", w.fillState(t))
	w.logKeyless(t, "RUN 2a, paused")

	older := b.startPrevious(t, fillQuick("tester older"))
	logs["release before"] = older
	state := func(p *dispatchProcess) bool { return p == newer }
	began = time.Now()
	load = w.start(t, "rolled", state, older, newer)
	time.Sleep(time.Minute)
	load.end()
	refused, slow := w.report(t, "RUN 2a, both builds write beside the paused fill", began, time.Now())
	w.logKeyless(t, "RUN 2a, after the writes of both builds")
	w.checkEnd(t, "after run 2a", bulk, older, newer)
	time.Sleep(3 * time.Second)
	midway := fillRead[int64](t, w, agreementDeadlocks)
	t.Logf("RUN 2a RESULT: %d writes refused, %d writes over 3 s, %d deadlocks reported so far; %s", refused, slow, midway-deadlocks, w.fillState(t))

	stop(t, older)
	began = time.Now()
	w.exec(t, `update key_fill_control set duty = 1, wal_bytes_per_second = $1, paused = false`, int64(1)<<40)
	ended := w.awaitFill(t, 10*time.Minute)
	t.Logf("the fill went on with release 1 alone and ended %t after %s; %s", ended, time.Since(began).Round(time.Second), w.fillState(t))
	w.checkEnd(t, "after the fill went on", bulk, newer)
	w.checkKeys(t, "after the fill went on")
	stop(t, newer)
	w.readLogs(t, logs)
	found := w.deadlocksAfter(t) - deadlocks
	t.Logf("RUN 2a AT THE END: %d deadlocks in all, fill ended %t", found, ended)
	if refused > 0 || slow > 0 || found > 0 || !ended {
		t.Errorf("FAULT run 2a: refused %d, slow %d, deadlocks %d, ended %t", refused, slow, found, ended)
	}
}

// TestTesterMigrationLandsInARunningFill rolls this tree out over an earlier release whose key fill runs.
func TestTesterMigrationLandsInARunningFill(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"agreements", "decision_keeps"} {
		t.Run(step, func(t *testing.T) { rollOutInARunningFill(t, step) })
	}
}

func rollOutInARunningFill(t *testing.T, step string) {
	t.Helper()
	b := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 3)
	w := newFillWorldOn(t, b, b.startPrevious)
	bulk := w.bulk(t, 5000, 100, 5000)
	deadlocks := fillRead[int64](t, w, agreementDeadlocks)
	older := b.startPrevious(t, fillQuick("tester older"))
	logs := map[string]*dispatchProcess{"the earlier release": older}
	always := func(*dispatchProcess) bool { return true }
	stands := func() string {
		return fillRead[string](t, w, `select coalesce(string_agg(format('%s: started %s, done %s, block %s, filled %s', table_name, started_at is not null, done_at is not null, next_block, filled), '; ' order by table_name), 'no row')
			from key_fills where table_name in ('agreements', 'decision_keeps')`)
	}
	refused, slow := 0, 0
	phase := func(name string, began time.Time) {
		r, s := w.report(t, name, began, time.Now())
		refused, slow = refused+r, slow+s
	}

	began := time.Now()
	load := w.start(t, "client", always, older)
	time.Sleep(time.Second)
	w.exec(t, `update key_fill_control set duty = 0.5, wal_bytes_per_second = 8388608, paused = false`)
	for deadline := time.Now().Add(10 * time.Minute); fillRead[int](t, w, `select count(*)::int from key_fills where table_name = $1 and started_at is not null and next_block > 0 and done_at is null`, step) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the fill never stood in %s: %s; %s", step, stands(), w.fillState(t))
		}
	}
	w.exec(t, `update key_fill_control set duty = 0.02, wal_bytes_per_second = 262144`)
	t.Logf("%s: the migration starts; %s", time.Now().Format("15:04:05.000"), stands())
	page := lanePage(t)
	migration := time.Now()
	run := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
	requireLaneMigrate(t, b.database, page, run)
	t.Logf("%s: the migration is done after %s; %s; %s", time.Now().Format("15:04:05.000"), time.Since(migration).Round(time.Millisecond), stands(), w.fillState(t))
	if done := fillRead[bool](t, w, `select coalesce(bool_and(done_at is not null), false) from key_fills where table_name = 'decision_keeps'`); !done {
		t.Errorf("FAULT: the migration left the step of decision_keeps open: %s", stands())
	}
	time.Sleep(5 * time.Second)
	load.end()
	phase("RUN 3 "+step+", the earlier release alone, before, during and after the migration", began)
	w.report(t, "RUN 3 "+step+", during the migration alone", migration, time.Now().Add(-5*time.Second))

	newer := b.startCurrent(t, fillQuick("tester newer"))
	logs["this tree"] = newer
	began = time.Now()
	load = w.start(t, "both", always, older, newer)
	time.Sleep(20 * time.Second)
	load.end()
	phase("RUN 3 "+step+", both releases", began)
	w.checkEnd(t, "with both releases up", bulk, older, newer)
	t.Logf("both releases up: %s; %s", stands(), w.fillState(t))
	open := fillRead[int](t, w, fillOpenSteps)

	began = time.Now()
	load = w.start(t, "alone", always, newer)
	stop(t, older)
	t.Logf("%s: the earlier release stopped with %d steps of the fill open", time.Now().Format("15:04:05.000"), open)
	w.exec(t, `update key_fill_control set duty = 0.5, wal_bytes_per_second = 8388608`)
	ended := w.awaitFill(t, 15*time.Minute)
	t.Logf("this tree ended the fill: %t, after %s; %s; %s", ended, time.Since(began).Round(time.Second), stands(), w.fillState(t))
	time.Sleep(5 * time.Second)
	load.end()
	phase("RUN 3 "+step+", this tree alone", began)
	w.checkEnd(t, "at the end", bulk, newer)
	w.logKeyless(t, "at the end")
	if wrong := fillRead[int](t, w, `select (select count(*) from agreements where project_key is null and owner is null)
		+ (select count(*) from agreements g join artifacts a on a.id = g.artifact_id where g.project_key is distinct from a.project_key)
		+ (select count(*) from agreements g join asks q on q.id = g.ask_id where g.project_key is distinct from split_part(q.issue_key, '-', 1))`); wrong != 0 {
		t.Errorf("FAULT at the end: %d rows of agreements without keys, or with another project than their document or question", wrong)
	}
	stop(t, newer)
	w.readLogs(t, logs)
	found := w.deadlocksAfter(t) - deadlocks
	t.Logf("RUN 3 %s RESULT: %d writes refused, %d writes over 3 s, %d deadlocks, %d steps open at the handover, fill ended %t", step, refused, slow, found, open, ended)
	if refused > 0 || slow > 0 || found > 0 || !ended || step == "agreements" && open == 0 {
		t.Errorf("FAULT run 3 %s: refused %d, slow %d, deadlocks %d, open at the handover %d, ended %t", step, refused, slow, found, open, ended)
	}
}

const oldPlacesStand = `select to_regclass('public.decision_keeps') is not null`

const testerDecisionsApart = `
	select coalesce(string_agg(format('%s: the old row is %s, and the newest agreement with its words is %s',
		thing.block_id, coalesce(k::text, 'missing'), coalesce(newest::text, 'missing')), e'\n'), '')
	from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
	left join decision_keeps k on k.artifact_id = thing.artifact_id and k.block_id = thing.block_id
	left join lateral (
		select g.text_sha256, g.changed_version, g.login, g.agreed_at from agreements g
		where g.artifact_id = thing.artifact_id and g.block_id = thing.block_id
		order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
	where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at)`

// TestTesterOldPlacesGoBesideLiveAgreements deletes the old places of an agreement under the server of the release before, while
// people use it and its key fill runs.
func TestTesterOldPlacesGoBesideLiveAgreements(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 3)
	w := newFillWorldOn(t, b, b.startPrevious)
	bulk := w.bulk(t, 5000, 100, 5000)
	deadlocks := fillRead[int64](t, w, agreementDeadlocks)
	keeper := fillRead[string](t, w, `select min(artifact_id::text || ' ' || block_id) from decision_keeps where kept_by = 'bulk2'`)
	document, block, _ := strings.Cut(keeper, " ")
	setKeeper := func(login string) {
		if err := pgx.BeginFunc(context.Background(), b.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(context.Background(), `update decision_keeps set kept_by = $1 where artifact_id = $2 and block_id = $3`, login, document, block)
			return err
		}); err != nil {
			t.Fatalf("set who the old row names: %v", err)
		}
	}
	older := b.startPrevious(t, fillQuick("tester older"))
	logs := map[string]*dispatchProcess{"the release before": older}
	always := func(*dispatchProcess) bool { return true }
	refused, slow := 0, 0
	phase := func(name string, from, to time.Time, counted bool) {
		r, s := w.report(t, name, from, to)
		if counted {
			refused, slow = refused+r, slow+s
		}
	}
	read := func(p *dispatchProcess) func() {
		stopped := make(chan struct{})
		var readers sync.WaitGroup
		for n := range 4 {
			readers.Go(func() {
				by := agreer{login: fmt.Sprintf("client%d", n)}
				for i := n; ; i++ {
					select {
					case <-stopped:
						return
					default:
					}
					began := time.Now()
					var into map[string]any
					err := by.write(p, http.MethodGet, "/api/v1/issues/"+w.issues[i%len(w.issues)]+"/decisions", nil, &into)
					w.note("read the decisions of an issue", began, err)
				}
			})
		}
		return sync.OnceFunc(func() { close(stopped); readers.Wait() })
	}
	page := lanePage(t)
	tuples := func() int {
		return fillRead[int](t, w, `select count(*)::int from graph_tuples where kind in ('kept_by', 'kept_text_sum')`)
	}
	migrate := func(name string, want int) {
		from := time.Now()
		run := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
		finishLaneMigrate(t, run, want)
		to := time.Now()
		t.Logf("%s: %s ended with %d, as it must, after %s; the old places stand: %t, links and values: %d; %s", to.Format("15:04:05.000"), name, want, to.Sub(from).Round(time.Millisecond), fillRead[bool](t, w, oldPlacesStand), tuples(), w.fillState(t))
		for line := range strings.Lines(run.Output.String()) {
			if regexp.MustCompile(`(?i)differ for|again|retry|lock|attempt|20270102062`).MatchString(line) {
				t.Logf("  migrate says: %.500s", line)
			}
		}
		phase("RUN 4, during "+name, from, to, false)
	}

	setKeeper("mallory")
	began := time.Now()
	load, unread := w.start(t, "client", always, older), read(older)
	time.Sleep(time.Second)
	w.exec(t, `update key_fill_control set duty = 0.25, wal_bytes_per_second = 2097152, paused = false`)
	migrate("the migration with one decision apart", 1)
	if !fillRead[bool](t, w, oldPlacesStand) || tuples() == 0 {
		t.Errorf("FAULT: the refused migration took the old places away")
	}
	time.Sleep(2 * time.Second)
	setKeeper("bulk2")
	for deadline := time.Now().Add(5 * time.Minute); fillRead[int](t, w, `select count(*)::int from key_fills where table_name = 'agreements' and started_at is not null and next_block > 0 and done_at is null`) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the fill never stood in agreements: %s", w.fillState(t))
		}
	}
	migrate("the migration once all is the same", 0)
	if fillRead[bool](t, w, oldPlacesStand) || tuples() != 0 {
		t.Errorf("FAULT: the old places are still there, with %d links and values", tuples())
	}
	time.Sleep(10 * time.Second)
	unread()
	load.end()
	phase("RUN 4, the release before alone, before, during and after both migrations", began, time.Now(), true)
	w.checkEnd(t, "with the release before alone, after the deletion", bulk, older)

	newer := b.startCurrent(t, fillQuick("tester newer"))
	logs["this tree"] = newer
	began = time.Now()
	load = w.start(t, "both", always, older, newer)
	time.Sleep(20 * time.Second)
	load.end()
	phase("RUN 4, both releases", began, time.Now(), true)
	w.checkEnd(t, "with both releases up", bulk, older, newer)
	open := fillRead[int](t, w, fillOpenSteps)
	began = time.Now()
	load = w.start(t, "alone", always, newer)
	stop(t, older)
	t.Logf("the release before stopped with %d steps of the fill open", open)
	w.exec(t, `update key_fill_control set duty = 1, wal_bytes_per_second = 1099511627776`)
	ended := w.awaitFill(t, 15*time.Minute)
	time.Sleep(5 * time.Second)
	load.end()
	phase("RUN 4, this tree alone", began, time.Now(), true)
	w.checkEnd(t, "at the end", bulk, newer)
	w.logKeyless(t, "at the end")
	if left := tuples(); left != 0 {
		t.Errorf("FAULT at the end: %d links and values of the old places came back", left)
	}
	stop(t, newer)
	w.readLogs(t, logs)
	found := w.deadlocksAfter(t) - deadlocks
	t.Logf("RUN 4 RESULT: %d writes refused, %d writes over 3 s, %d deadlocks, fill ended %t", refused, slow, found, ended)
	if refused > 0 || slow > 0 || found > 0 || !ended {
		t.Errorf("FAULT run 4: refused %d, slow %d, deadlocks %d, ended %t", refused, slow, found, ended)
	}
}

func testerReadAgreements(t *testing.T, database *store.Store, statement string) agreementLog {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), statement)
	if err != nil {
		t.Fatalf("read the stored agreements: %v", err)
	}
	stored := agreementLog{}
	var key agreementKey
	var row agreementRow
	if _, err := pgx.ForEachRow(rows, []any{&key.login, &key.thing, &key.words, &row.version, &row.tokenID, &row.session, &row.at}, func() error {
		stored[key] = row
		return nil
	}); err != nil {
		t.Fatalf("read the stored agreements: %v", err)
	}
	return stored
}
