//go:build upkeepbuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const upkeepFixtureProject = "UPKP"

const upkeepIssueTextHash = `encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')`

const (
	upkeepExpandedBuildVariable = "DISPATCH_UPKEEP_EXPANDED_BUILD"
	upkeepExpandedCommit        = "14607803e07e9c5fcbd8e69c7b49a65dbf7c75bf"
)

func openUpkeepBuild(t *testing.T, variable, commit, what string) previousBuild {
	t.Helper()
	if _, set := os.LookupEnv(variable); !set {
		t.Fatalf("%s is required for %s; build commit %s with packages/envoy/scripts/build-dispatch-build.sh --commit %s --out <dir>, then set %s=<dir>",
			variable, what, commit, commit, variable)
	}
	return openPinnedBuild(t, variable, commit, what, "upkeep compatibility fixture")
}

func TestAColdStartWithTheKeptTriggersKeepsEverySeededItem(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	testSeededColdStart(t, false)
}

func TestAColdStartOnTheDroppedSchemaEmbedsASeededQueueOnlyItem(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	testSeededColdStart(t, true)
}

func openColdStartFixture(t *testing.T, dropped bool) *store.Store {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_COLD_START_TEMPLATES") == "1" && !storetest.WithoutOwableIndexes() {
		template := "dispatch_cold_start_kept"
		if dropped {
			template = "dispatch_cold_start_dropped"
		}
		db := storetest.WithCoverageClock(t, storetest.OpenSnapshot(t, template))
		holdHeadUpkeepRecount(t, db)
		return db
	}
	db := storetest.WithCoverageClock(t, storetest.Open(t))
	if dropped {
		upkeepExec(t, db, kepttriggers.DropSQL)
	}
	holdHeadUpkeepRecount(t, db)
	seed := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../dispatch-seed"})
	cmd := exec.CommandContext(t.Context(), seed, "--no-migrate", "--scale", "0.0002", "--database-url", db.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed the cold start: %v\n%s", err, output)
	}
	return db
}

func testSeededColdStart(t *testing.T, dropped bool) {
	t.Helper()
	db := openColdStartFixture(t, dropped)
	var kind, window, first, second string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select kind,id from embedding_queue where kind='document_block' order by id limit 1`).Scan(&kind, &window))
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select min(id),max(id) from embeddings where kind='issue' and embedding is not null`).Scan(&first, &second))
	if first == second || upkeepSQLBool(t, db, `select exists(select from embeddings where kind=$1 and id=$2 and text_snapshot <> '')`, kind, window) == dropped {
		t.Fatal("the seed did not leave two embedded issues and a window in the expected old shape")
	}
	requireNoUpkeepMarks(t, db)
	unedited := seededUpkeepSnapshot(t, db, first, second)
	seededShape := releaseBeforeShape
	if dropped {
		seededShape = headShape
	}
	seeded := requireUpkeepItemsMatchSource(t, db, seededShape)
	seededWindows := upkeepWindows(t, db, seededShape)
	const loopLeaseNamespace int32 = 0x4C4F4F50
	holdUpkeepSessionLock(t, db, "$1, hashtext($2)", loopLeaseNamespace, docs.BlockIndexLease)
	gateHold := takeUpkeepLaneHold(t, db)
	upkeepExec(t, db, `create function test_hold_upkeep_fill() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(hashtext('test-upkeep-fill')); return null; end $$;
		create trigger test_hold_upkeep_fill before delete on search_upkeep_counts
		for each statement execute function test_hold_upkeep_fill()`)
	fillPID, releaseFill := holdUpkeepSessionLock(t, db, "hashtext($1)", "test-upkeep-fill")
	p := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, db), dispatchOptions{Env: map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}})
	defer func() {
		if t.Failed() {
			t.Logf("Dispatch output:\n%s", p.Output.String())
		}
	}()
	p.waitHealthy(t)
	if !dropped {
		p.awaitLoggedLine(t, coverageRecountedLine)
	}
	upkeepTitle(t, p, first, "A cold edit before marking begins")
	if dropped {
		requireBothUpkeepRoutesNotFilled(t, p)
	} else {
		assertUpkeepRoutes(t, db, readCoverageOracles(t).before, p)
	}
	upkeepRequire(t, gateHold.Release(t.Context()))
	waitForUpkeepCount(t, db, p, "activation's first fill to wait on the session lock", func(waiters int) bool { return waiters > 0 },
		`select count(*) from pg_locks where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))`, fillPID)
	upkeepTitle(t, p, second, "A cold edit after marking begins")
	if dropped {
		requireBothUpkeepRoutesNotFilled(t, p)
	} else {
		assertUpkeepRoutes(t, db, readCoverageOracles(t).before, p)
	}
	releaseFill()
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	requireUpkeepItemsSame(t, seeded, requireUpkeepItemsMatchSource(t, db, headShape), first, second)
	if !upkeepSQLBool(t, db, `select count(*)=2 from embedding_queue where kind='issue' and id=any($1) and text_snapshot like 'A cold edit%'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select count(*)=2 and count(distinct id)=2 from search_upkeep_enqueues
			where kind='issue' and id=any($1) and outcome='queued'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window) {
		t.Fatal("activation did not preserve the seed's waiting window and enqueue each cold edit once")
	}
	requireSeededUpkeepSnapshot(t, unedited, seededUpkeepSnapshot(t, db, first, second))
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	stop(t, p)
	env, _ := upkeepModel(t, "")
	p = startDispatchProcessWith(t, storetest.CoverageClockDSN(t, db), dispatchOptions{Env: env})
	p.waitHealthy(t)
	upkeepWaitFor(t, db, "the first vector for the seeded window", `select exists(select from embeddings where kind=$1 and id=$2 and embedding is not null)
		and not exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window)
	waitForUpkeepCount(t, db, p, "the model to finish the seed's other waiting items", func(pending int) bool { return pending == 0 },
		`select count(*) from embedding_queue where not dead`)
	waitForNoUpkeepMarks(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	requireUpkeepItemsMatchSource(t, db, headShape)
	requireUpkeepWindowsKept(t, seededWindows, upkeepWindows(t, db, headShape))
	requireNoUpkeepMarks(t, db)
}

func requireBothUpkeepRoutesNotFilled(t *testing.T, p *dispatchProcess) {
	t.Helper()
	for _, path := range upkeepCoveragePaths {
		answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusServiceUnavailable || !strings.Contains(string(answer.body), "SEARCH_COVERAGE_NOT_FILLED") {
			t.Fatalf("%s before activation: %s", path, answer)
		}
	}
}

func waitForUpkeepGate(t *testing.T, db *store.Store, want bool) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the upkeep gate to be on=%t", want), func() (error, bool) {
		gate, err := upkeep.ReadGate(reading, db.Pool)
		return err, err == nil && gate.On == want
	})
}

type upkeepCount struct {
	rows int
	err  error
}

func waitForUpkeepCount(t *testing.T, db *store.Store, p *dispatchProcess, what string, reached func(rows int) bool, sql string, args ...any) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, what, func() (withOutput[upkeepCount], bool) {
		var count upkeepCount
		count.err = db.Pool.QueryRow(reading, sql, args...).Scan(&count.rows)
		return readWith(count, p.Output), count.err == nil && reached(count.rows)
	})
}

func requireNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	marks, err := standingUpkeepMarks(t.Context(), db)
	upkeepRequire(t, err)
	if len(marks) != 0 {
		t.Fatalf("the worker left marks of its own sources:\n%s", strings.Join(marks, "\n"))
	}
}

func standingUpkeepMarks(ctx context.Context, db *store.Store) ([]string, error) {
	var dropped bool
	if err := db.Pool.QueryRow(ctx, `select not exists(select from pg_attribute
		where attrelid = 'public.embeddings'::regclass and attname = 'dead' and not attisdropped)`).Scan(&dropped); err != nil {
		return nil, err
	}
	query := `select format(
		'id=%s source=%s kind=%s owner=%s row=%s items=%s xid=%s written_at=%s read_at=%s queue=%s vector=%s',
		m.id, m.source, coalesce(m.kind, ''), split_part(coalesce(m.key, ''), '#', 1), split_part(coalesce(m.key, ''), '#', 2),
		coalesce(m.items::text, ''), m.xid, m.written_at, clock_timestamp(),
		coalesce((select format('hash=%s dead=%s', q.content_hash, q.dead) from embedding_queue q
			where q.kind = m.kind and q.id = m.key), 'none'),
		coalesce((select format('hash=%s embedded=%s dead=%s', e.content_hash, e.embedded_hash, e.dead) from embeddings e
			where e.kind = m.kind and e.id = m.key), 'none'))
		from search_upkeep_marks m where m.source = any($1) order by m.id`
	if dropped {
		query = strings.Replace(query, "e.embedded_hash, e.dead)", "e.embedded_hash, 'dropped')", 1)
	}
	rows, err := db.Pool.Query(ctx, query, upkeep.OwnSources)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func waitForNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the worker to drain its marks", func() (string, bool) {
		marks, err := standingUpkeepMarks(reading, db)
		if err != nil {
			return err.Error(), false
		}
		return strings.Join(marks, "\n"), len(marks) == 0
	})
}

const noOwnerOwedWindows = `not exists (select from document_block_versions where version is null or windows_owed_at is not null)
	and not exists (select from comment_block_state where owed_at is not null or windows_owed_at is not null)
	and not exists (select from message_block_state where owed_at is not null or windows_owed_at is not null)
	and not exists (select from ask_block_state where owed_at is not null or windows_owed_at is not null)`

func waitForNoOwnerOwedWindows(t *testing.T, db *store.Store) {
	t.Helper()
	waitForBlockIndex(t, db, "the head's block index to owe no owner blocks or windows", `select `+noOwnerOwedWindows)
}

type upkeepShape bool

const (
	releaseBeforeShape upkeepShape = false
	headShape          upkeepShape = true
)

type upkeepItem struct{ kind, id string }

type upkeepItemState struct {
	hash, project string
	stored, dead  bool
}

var upkeepShapeItems = map[upkeepShape]string{
	releaseBeforeShape: `select e.kind, e.id,
			case when e.embedded_hash is distinct from e.content_hash or coalesce(e.dead, false)
				or (e.embedding is not null and e.embedded_hash = e.content_hash) then coalesce(e.content_hash, '') else '' end,
			coalesce(e.project_key, ''),
			coalesce(e.embedding is not null and e.embedded_hash = e.content_hash, false), coalesce(e.dead, false),
			e.content_hash = encode(sha256(convert_to(e.text_snapshot, 'UTF8')), 'hex')
		from embeddings e where e.kind = 'issue' or e.text_snapshot ~ '[^[:space:]]'`,
	headShape: `select kind, id, coalesce(hash, ''), project, stored, dead,
			hash = encode(sha256(convert_to(text, 'UTF8')), 'hex')
		from (select coalesce(e.kind, q.kind) as kind, coalesce(e.id, q.id) as id,
			case when q.id is not null then q.content_hash when e.embedding is not null then e.embedded_hash end as hash,
			coalesce(case when q.id is not null then q.project_key else e.project_key end, '') as project,
			q.id is null and e.embedding is not null as stored, coalesce(q.dead, false) as dead,
			case when q.id is not null then q.text_snapshot else e.text_snapshot end as text
			from embeddings e full join embedding_queue q using (kind, id)) i
		where kind = 'issue' or text ~ '[^[:space:]]'`,
}

func readUpkeepItems(t *testing.T, tx pgx.Tx, shape upkeepShape) (map[upkeepItem]upkeepItemState, map[upkeepItem]bool) {
	t.Helper()
	held, ofText := map[upkeepItem]upkeepItemState{}, map[upkeepItem]bool{}
	var item upkeepItem
	var state upkeepItemState
	var matches *bool
	rows, err := tx.Query(t.Context(), upkeepShapeItems[shape])
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&item.kind, &item.id, &state.hash, &state.project, &state.stored, &state.dead, &matches}, func() error {
		held[item] = state
		ofText[item] = matches != nil && *matches
		return nil
	})
	upkeepRequire(t, err)
	return held, ofText
}

func requireUpkeepItemsMatchSource(t *testing.T, db *store.Store, shape upkeepShape) map[upkeepItem]upkeepItemState {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	upkeepRequire(t, err)
	defer tx.Rollback(t.Context())
	held, ofText := readUpkeepItems(t, tx, shape)
	want := map[string]upkeepItemState{}
	var key string
	var issue upkeepItemState
	rows, err := tx.Query(t.Context(), `select i.key, `+upkeepIssueTextHash+`, i.project_key from issues i
		where issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]'`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&key, &issue.hash, &issue.project}, func() error {
		want[key] = issue
		return nil
	})
	upkeepRequire(t, err)
	ownerProject := map[upkeepItem]string{}
	var window upkeepItem
	var project string
	windowIDs := `select kind, id from embeddings where kind <> 'issue'`
	if shape == headShape {
		windowIDs += ` union select kind, id from embedding_queue where kind <> 'issue'`
	}
	rows, err = tx.Query(t.Context(), `select kind, id, coalesce(public.embeddings_owner_project_key(kind, id), '') from (`+windowIDs+`) w`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&window.kind, &window.id, &project}, func() error {
		ownerProject[window] = project
		return nil
	})
	upkeepRequire(t, err)
	var differences []string
	for key, w := range want {
		if got := held[upkeepItem{"issue", key}]; got.hash != w.hash || got.project != w.project {
			differences = append(differences, fmt.Sprintf("issue %s holds or waits for %+v; the source wants its current text %.12s in project %q", key, got, w.hash, w.project))
		}
	}
	for item, got := range held {
		switch {
		case item.kind == "issue":
			if _, ok := want[item.id]; !ok {
				differences = append(differences, fmt.Sprintf("issue item %s, %+v, has no issue with text", item.id, got))
			}
		case got.hash == "":
			differences = append(differences, fmt.Sprintf("%s %s holds no vector of its text and waits for nothing", item.kind, item.id))
		case !ofText[item]:
			differences = append(differences, fmt.Sprintf("%s %s holds or waits for %+v, which is not the hash of its text", item.kind, item.id, got))
		case got.project != ownerProject[item]:
			differences = append(differences, fmt.Sprintf("%s %s holds or waits for %+v; its owner's project in the source is %q", item.kind, item.id, got, ownerProject[item]))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("items that differ from the source:\n%s", strings.Join(differences, "\n"))
	}
	return held
}

func requireUpkeepItemsSame(t *testing.T, before, after map[upkeepItem]upkeepItemState, except ...string) {
	t.Helper()
	items := map[upkeepItem]bool{}
	for item := range before {
		items[item] = true
	}
	for item := range after {
		items[item] = true
	}
	var differences []string
	for item := range items {
		if item.kind == "issue" && slices.Contains(except, item.id) {
			continue
		}
		old, wasHeld := before[item]
		got, isHeld := after[item]
		if wasHeld != isHeld || old != got {
			differences = append(differences, fmt.Sprintf("%s %s holds %+v (present %t); before the operation it held %+v (present %t)", item.kind, item.id, got, isHeld, old, wasHeld))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("items the operation changed:\n%s", strings.Join(differences, "\n"))
	}
}

func upkeepWindows(t *testing.T, db *store.Store, shape upkeepShape) map[string][]string {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	upkeepRequire(t, err)
	defer tx.Rollback(t.Context())
	held, _ := readUpkeepItems(t, tx, shape)
	windows := map[string][]string{}
	for item := range held {
		if item.kind != "issue" {
			owner, _, _ := strings.Cut(item.id, "#")
			windows[item.kind+":"+owner] = append(windows[item.kind+":"+owner], item.id)
		}
	}
	for _, ids := range windows {
		slices.Sort(ids)
	}
	return windows
}

func requireUpkeepWindowsKept(t *testing.T, before, after map[string][]string, touched ...string) {
	t.Helper()
	var differences []string
	for owner, windows := range before {
		if !slices.Contains(touched, owner) && !slices.Equal(windows, after[owner]) {
			differences = append(differences, fmt.Sprintf("%s holds windows %v; before the operation it held %v", owner, after[owner], windows))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("owners whose windows the operation changed:\n%s", strings.Join(differences, "\n"))
	}
}

func prepareUpkeepProjectWithoutGate(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"UPKP","name":"Upkeep rollout"}`, http.StatusCreated)
}

func createUpkeepIssue(t *testing.T, p *dispatchProcess, title string) model.Issue {
	t.Helper()
	var issue model.Issue
	body, err := json.Marshal(map[string]any{"project": upkeepFixtureProject, "title": title, "spec": "The first specification.", "force": true})
	upkeepRequire(t, err)
	upkeepRequire(t, json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated), &issue))
	if issue.Key == "" {
		t.Fatal("create issue returned no issue key")
	}
	return issue
}

func upkeepTitle(t *testing.T, p *dispatchProcess, key, title string) {
	t.Helper()
	p.call(t, http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"title":%q}`, title), http.StatusOK)
}

func readModelRequest(t *testing.T, w http.ResponseWriter, r *http.Request, request any) bool {
	t.Helper()
	body, cutOff := io.ReadAll(r.Body)
	if cutOff != nil {
		return false
	}
	if err := json.Unmarshal(body, request); err != nil {
		t.Errorf("model request: %v", err)
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func upkeepModel(t *testing.T, reject string) (map[string]string, *atomic.Int64) {
	t.Helper()
	calls := new(atomic.Int64)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Texts []string `json:"texts"`
		}
		if !readModelRequest(t, w, r, &request) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for _, text := range request.Texts {
			if reject != "" && strings.Contains(text, reject) {
				calls.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"message":"Rejected fixture text"}`)
				return
			}
		}
		writeUpkeepVectors(w, len(request.Texts))
	}))
	t.Cleanup(s.Close)
	return upkeepModelEnv(s.URL), calls
}

func writeUpkeepVectors(w http.ResponseWriter, n int) {
	vector := "[1" + strings.Repeat(",0", embed.Dimension-1) + "]"
	fmt.Fprintf(w, `{"embeddings":{"float":[%s]}}`, strings.TrimSuffix(strings.Repeat(vector+",", n), ","))
}

func upkeepModelEnv(url string) map[string]string {
	return map[string]string{
		"AWS_REGION": "us-west-2", "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture",
		"AWS_ENDPOINT_URL": url, "AWS_MAX_ATTEMPTS": "1",
	}
}

func readUpkeepState(t *testing.T, db *store.Store) (marking, activated bool) {
	t.Helper()
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select marking, activated_at is not null from search_upkeep_state where id`).Scan(&marking, &activated))
	return marking, activated
}

func holdHeadUpkeepRecount(t *testing.T, db *store.Store) {
	t.Helper()
	holdUpkeepSessionLock(t, db, "hashtext($1)", "search-upkeep-recount")
}

func holdUpkeepSessionLock(t *testing.T, db *store.Store, keys string, args ...any) (uint32, func()) {
	t.Helper()
	conn, err := db.Pool.Acquire(t.Context())
	upkeepRequire(t, err)
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock(`+keys+`)`, args...); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		defer conn.Release()
		var freed bool
		if err := conn.QueryRow(context.Background(), `select pg_advisory_unlock(`+keys+`)`, args...).Scan(&freed); err != nil || !freed {
			_ = conn.Conn().Close(context.Background())
			t.Errorf("release advisory lock %v: freed %v, %v", args, freed, err)
		}
	})
	t.Cleanup(release)
	return conn.Conn().PgConn().PID(), release
}

func seededUpkeepSnapshot(t *testing.T, db *store.Store, edited ...string) map[string]json.RawMessage {
	t.Helper()
	var result string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(kind || ':' || id, to_jsonb(i)), '{}')::text
	from (
		select coalesce(e.kind,q.kind) as kind, coalesce(e.id,q.id) as id,
			coalesce(q.content_hash,e.content_hash) as hash, coalesce(q.project_key,e.project_key) as project,
			q.id is not null as queued,
			coalesce(e.embedding is not null and e.embedded_hash=coalesce(q.content_hash,e.content_hash),false) as stored
		from embeddings e full join embedding_queue q using(kind,id)
		where coalesce(e.kind,q.kind)<>'issue' or not (coalesce(e.id,q.id)=any($1))
	) i`, edited).Scan(&result))
	var items map[string]json.RawMessage
	upkeepRequire(t, json.Unmarshal([]byte(result), &items))
	return items
}

func requireSeededUpkeepSnapshot(t *testing.T, before, after map[string]json.RawMessage) {
	t.Helper()
	for item, old := range before {
		if got := after[item]; string(got) != string(old) {
			t.Fatalf("first activation changed unedited item %s: seeded %s, now %s", item, old, got)
		}
	}
	for item, got := range after {
		if _, ok := before[item]; !ok {
			t.Fatalf("first activation added unedited item %s: %s", item, got)
		}
	}
}
