package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type recoveryTokens struct {
	*workflowTokenRecorder
	down atomic.Pointer[string]
}

func (r *recoveryTokens) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	if down := r.down.Load(); down != nil && strings.EqualFold(repo.String(), *down) {
		return false, errors.New("GitHub answered 502 for " + repo.String())
	}
	return r.workflowTokenRecorder.InstalledOn(ctx, role, repo)
}

func (r *recoveryTokens) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return r.InstalledOn(ctx, role, repo)
}

type listingFront struct {
	url      string
	proxy    atomic.Pointer[httputil.ReverseProxy]
	mu       sync.Mutex
	whole    int
	listings int
	watch    string
	seen     []int64
	hold     chan struct{}
	held     chan int
}

func newListingFront(t *testing.T) *listingFront {
	t.Helper()
	f := &listingFront{held: make(chan int, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.proxy.Load().ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func (f *listingFront) forward(t *testing.T, target string) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(upstream)
		p.Out.Host = p.In.Host
		p.Out.Header.Del("Accept-Encoding")
	}, FlushInterval: -1}
	proxy.ModifyResponse = f.listed
	f.proxy.Store(proxy)
}

func (f *listingFront) listed(response *http.Response) error {
	if response.Request.Method != http.MethodGet || response.Request.URL.Path != "/api/v2/issues" || response.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return err
	}
	var page struct {
		Total int `json:"total"`
		Items []struct {
			Key     string `json:"key"`
			LastSeq int64  `json:"last_seq"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if page.Total < f.whole {
		return nil
	}
	for _, item := range page.Items {
		if f.watch != "" && item.Key == f.watch {
			f.seen = append(f.seen, item.LastSeq)
		}
	}
	if strings.Contains(strings.Join(response.Header.Values("Link"), ","), `rel="next"`) {
		return nil
	}
	f.listings++
	listing, hold := f.listings, f.hold
	if hold == nil {
		return nil
	}
	f.mu.Unlock()
	defer f.mu.Lock()
	select {
	case f.held <- listing:
	default:
	}
	select {
	case <-hold:
	case <-response.Request.Context().Done():
	}
	return nil
}

func (f *listingFront) watchFor(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watch = key
}

func (f *listingFront) holdListings() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	hold := make(chan struct{})
	f.hold = hold
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hold = nil
		close(hold)
	}
}

func (f *listingFront) seenIn() (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) == 0 {
		return 0, false
	}
	return f.seen[len(f.seen)-1], true
}

func (f *listingFront) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listings
}

type heldStage struct {
	generation int64
	backend    uint32
}

type publishedGeneration struct {
	generation int64
	staged     int
}

type recoveryStatement struct {
	sql      string
	began    time.Time
	recovery bool
}

type recoveryStatementKey struct{}

type recoveryTrace struct {
	mu        sync.Mutex
	bound     time.Duration
	stages    map[int64]int
	staged    map[int64]int
	widest    int
	order     []int64
	published []publishedGeneration
	discarded int64
	abandoned int64
	overruns  []string
	longest   map[string]time.Duration
	holdAt    int
	held      chan heldStage
	release   chan struct{}
}

func newRecoveryTrace(bound time.Duration, holdAt int) *recoveryTrace {
	return &recoveryTrace{bound: bound, stages: map[int64]int{}, staged: map[int64]int{}, longest: map[string]time.Duration{},
		holdAt: holdAt, held: make(chan heldStage, 1), release: make(chan struct{})}
}

func recoveryWork(sql string) string {
	switch {
	case strings.HasPrefix(sql, "select key, seq, claim_seq from dispatch_recovery_rows"):
		return "stage read"
	case strings.Contains(sql, "set state = 'discarded'") && strings.Contains(sql, "listing <>"):
		return "discard on a changed listing"
	case strings.Contains(sql, "set state = 'discarded'"):
		return "discard at boot"
	case strings.HasPrefix(sql, "insert into dispatch_recovery_generations"):
		return "begin a generation"
	case strings.Contains(sql, "set state = 'published'"):
		return "publish"
	case strings.Contains(sql, "fold_dispatch_recovery"):
		return "copy"
	case strings.Contains(sql, "dispatch_recovery"):
		return "other recovery work"
	}
	return ""
}

func (r *recoveryTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch recoveryWork(data.SQL) {
	case "stage read":
		r.stage(ctx, conn, data.Args)
	case "publish":
		r.publish(data.Args)
	}
	return context.WithValue(ctx, recoveryStatementKey{}, &recoveryStatement{sql: data.SQL, began: time.Now(), recovery: recoveryWork(data.SQL) != ""})
}

func (r *recoveryTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(recoveryStatementKey{}).(*recoveryStatement); ok && statement.recovery {
		r.ended(recoveryWork(statement.sql), statement.began, data.CommandTag, data.Err)
	}
}

func (r *recoveryTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, recoveryStatementKey{}, &recoveryStatement{sql: "stage batch", began: time.Now()})
}

func (r *recoveryTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if statement, ok := ctx.Value(recoveryStatementKey{}).(*recoveryStatement); ok && strings.Contains(data.SQL, "dispatch_recovery") {
		statement.recovery = true
	}
}

func (r *recoveryTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if statement, ok := ctx.Value(recoveryStatementKey{}).(*recoveryStatement); ok && statement.recovery {
		r.ended(statement.sql, statement.began, pgconn.CommandTag{}, data.Err)
	}
}

func (r *recoveryTrace) stage(ctx context.Context, conn *pgx.Conn, args []any) {
	if len(args) < 2 {
		return
	}
	generation, _ := args[0].(int64)
	keys, _ := args[1].([]string)
	r.mu.Lock()
	if r.stages[generation] == 0 {
		r.order = append(r.order, generation)
	}
	r.stages[generation]++
	r.staged[generation] += len(keys)
	r.widest = max(r.widest, len(keys))
	hold := r.holdAt != 0 && len(r.order) == 1 && r.stages[generation] == r.holdAt
	r.mu.Unlock()
	if !hold {
		return
	}
	r.held <- heldStage{generation: generation, backend: conn.PgConn().PID()}
	select {
	case <-r.release:
	case <-ctx.Done():
	}
}

func (r *recoveryTrace) widestNow() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.widest
}

func (r *recoveryTrace) publish(args []any) {
	if len(args) < 1 {
		return
	}
	generation, _ := args[0].(int64)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, publishedGeneration{generation: generation, staged: r.staged[generation]})
}

func (r *recoveryTrace) ended(work string, began time.Time, tag pgconn.CommandTag, err error) {
	took := time.Since(began)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.longest[work] = max(r.longest[work], took)
	if err != nil && (pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded)) {
		r.overruns = append(r.overruns, fmt.Sprintf("%s ended after %s: %v", work, took.Round(time.Millisecond), err))
	}
	if err != nil {
		return
	}
	switch work {
	case "discard on a changed listing":
		r.discarded += tag.RowsAffected()
	case "discard at boot":
		r.abandoned += tag.RowsAffected()
	}
}

func (r *recoveryTrace) overrun() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.overruns)
}

func (r *recoveryTrace) report() (order []int64, published []publishedGeneration, discarded, abandoned int64, longest map[string]time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	longest = make(map[string]time.Duration, len(r.longest))
	for work, took := range r.longest {
		longest[work] = took.Round(time.Millisecond)
	}
	return slices.Clone(r.order), slices.Clone(r.published), r.discarded, r.abandoned, longest
}

func (r *recoveryTrace) deadlineKept(t *testing.T, when string) {
	t.Helper()
	if overruns := r.overrun(); len(overruns) != 0 {
		t.Fatalf("%s a Dispatch recovery transaction ran past its %s database deadline: %s", when, r.bound, strings.Join(overruns, "; "))
	}
}

func seedClosedHistory(t *testing.T, database, like, repo string, first, count int) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("seed: connect to the scratch Dispatch's database: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	began := time.Now()
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table issues disable trigger user`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo, last_seq, closed_at, created_at, updated_at)
			select project_key || '-' || n, project_key, n, 'Closed history ' || n, 'done', created_by,
			       'h' || lpad(n::text, 8, '0'), nullif($4, ''), last_seq, now(), now(), now()
			  from issues, generate_series($2::int, $3::int) n
			 where key = $1`, like, first, first+count-1, repo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `alter table issues enable trigger user`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update projects set next_number = greatest(next_number, $2::int)
			where key = (select project_key from issues where key = $1)`, like, first+count)
		return err
	}); err != nil {
		t.Fatalf("seed: write %d closed issues after %s: %v", count, like, err)
	}
	t.Logf("seeded %d closed issues on %q in the scratch Dispatch in %s", count, repo, time.Since(began).Round(time.Millisecond))
}

type recoveryScenario struct {
	closed, tools int
	attempt       time.Duration
	holdAt        int
}

type recoveryRig struct {
	*personHandoverRig
	front  *listingFront
	trace  *recoveryTrace
	tokens *recoveryTokens
	first  int
}

func newRecoveryRig(t *testing.T, s recoveryScenario) *recoveryRig {
	t.Helper()
	front := newListingFront(t)
	front.whole = s.closed
	r := newPersonHandoverRigOn(t, scratchDispatchOptions{natsURL: testnats.URL(t), env: []string{"DISPATCH_PROOF_ORIGINS=" + front.url}}, 2)
	front.forward(t, r.baseURL)
	r.cfg.DispatchURL = front.url
	rig := &recoveryRig{personHandoverRig: r, front: front, tokens: &recoveryTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, first: 100000}
	bound := productionAppCalls().attempt
	if s.attempt != 0 {
		bound = s.attempt
	}
	rig.trace = newRecoveryTrace(bound, s.holdAt)
	r.bootRuntime = fake.NewRuntime()
	r.tune = func(o *overrides) {
		o.workflowTokens = rig.tokens
		o.storeTracer = rig.trace
		o.readRetry = &bootprobe.Retry{Initial: 100 * time.Millisecond, Max: 400 * time.Millisecond, Attempts: 5}
		if s.attempt != 0 {
			calls := productionAppCalls()
			calls.attempt = s.attempt
			o.appCalls = &calls
		}
	}
	return rig
}

func (r *recoveryRig) eligible(title, repo string) string {
	r.t.Helper()
	fields := map[string]any{"labels": []string{"legion"}}
	if repo != "" {
		fields["repo"] = repo
	}
	key := r.create(asSession, title, fields).Key
	setDispatchStatus(r.t, r.baseURL, key, "todo")
	return key
}

func (r *recoveryRig) architectStarts(key string) int {
	starts := 0
	for _, role := range r.launchedRoles(key) {
		if role == claim.RoleArchitect {
			starts++
		}
	}
	return starts
}

func (r *recoveryRig) closedKey(n int) string {
	return r.cfg.Project + "-" + strconv.Itoa(r.first+n)
}

func (r *recoveryRig) mirrored(t *testing.T, count int) (done, seqs int) {
	t.Helper()
	keys := make([]string, count)
	for n := range count {
		keys[n] = r.closedKey(n)
	}
	if err := r.pool.QueryRow(t.Context(), `select count(*) filter (where status = 'done'), count(distinct status_seq)
		from dispatch_issues where key = any($1)`, keys).Scan(&done, &seqs); err != nil {
		t.Fatalf("read the copy of the closed history: %v", err)
	}
	return done, seqs
}

func (r *recoveryRig) recoveredAndAdmitted(t *testing.T, keys ...string) {
	t.Helper()
	settled(t, r.d, fmt.Sprintf("recover its repositories and admit %v", keys), func(s api.State) bool {
		for _, key := range keys {
			if !slices.Contains(s.Admission.Active, key) {
				return r.trace.overrunNow()
			}
		}
		return true
	})
	r.trace.deadlineKept(t, "while the recovery admitted its eligible work")
	for _, key := range keys {
		r.admitted(key)
	}
}

func (r *recoveryTrace) overrunNow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.overruns) != 0
}

func TestTheStartupRecoveryOfAClosedHistoryPublishesWholeListingsAndAdmitsItsWorkOnceAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	t.Run("startup_interrupt_retry_scope_and_newer_event", func(t *testing.T) {
		t.Parallel()
		recoverAClosedHistoryAtStartup(t, recoveryScenario{closed: 3000, tools: 300, attempt: 5 * time.Second, holdAt: 3})
	})
	t.Run("hold_released_while_the_run_copies_a_published_generation", func(t *testing.T) {
		t.Parallel()
		releaseTheHoldWhileTheRunCopies(t)
	})
}

func recoverAClosedHistoryAtStartup(t *testing.T, s recoveryScenario) {
	began := time.Now()
	r := newRecoveryRig(t, s)
	first := r.eligible("Rotate the signing keys before the audit", "")
	seedClosedHistory(t, r.scratch.database, first, "", r.first, s.closed)
	seedClosedHistory(t, r.scratch.database, first, "acme/tools", r.first+s.closed, s.tools)
	raced := r.closedKey(0)
	r.front.watchFor(raced)
	r.boot()
	t.Logf("the daemon booted on %d closed issues and %s, eligible work on acme/widgets, after %s", s.closed+s.tools, first, time.Since(began).Round(time.Millisecond))

	testwait.Eventually(t, "the recovery's first listing to stage its third batch, to stage an unbounded batch or to run past its database deadline", func() bool {
		return len(r.trace.held) != 0 || r.trace.widestNow() > recoveryMirrorBatchSize || r.trace.overrunNow()
	})
	if widest := r.trace.widestNow(); widest > recoveryMirrorBatchSize {
		t.Fatalf("while the recovery staged its first listing one stage transaction held %d rows; want bounded batches of at most %d", widest, recoveryMirrorBatchSize)
	}
	r.trace.deadlineKept(t, "while the recovery staged its first listing")
	interrupted := <-r.trace.held
	var staged, visible int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from dispatch_recovery_rows where generation = $1),
		(select count(*) from published_dispatch_recovery_rows where generation = $1)`, interrupted.generation).Scan(&staged, &visible); err != nil {
		t.Fatal(err)
	}
	if staged != 2*recoveryMirrorBatchSize || visible != 0 {
		t.Fatalf("the interrupted generation %d holds %d staged rows, %d of them published to readers; want two batches of %d staged and none published",
			interrupted.generation, staged, visible, recoveryMirrorBatchSize)
	}
	t.Logf("the recovery's first listing (scope acme/widgets) stands at generation %d with %d of its %d rows staged and none visible to readers",
		interrupted.generation, staged, s.closed)

	down := "acme/tools"
	r.tokens.down.Store(&down)
	second := r.eligible("Move the nightly export onto the tools runner", "acme/tools")
	testwait.Eventually(t, "the daemon to leave acme/tools unread once GitHub answered nothing for it", func() bool {
		return strings.Contains(r.logs.String(), "GitHub did not answer for the repository an issue names") && strings.Contains(r.logs.String(), `"repo":"acme/tools"`)
	})
	release := r.front.holdListings()
	if _, err := r.pool.Exec(t.Context(), `select pg_terminate_backend($1)`, int32(interrupted.backend)); err != nil {
		t.Fatalf("end the connection of the staging transaction: %v", err)
	}
	r.tokens.down.Store(nil)
	close(r.trace.release)
	testwait.Eventually(t, "the interrupted pass to fail and be recovered again", func() bool {
		return strings.Contains(r.logs.String(), "were not recovered from Dispatch's listing; recovering them again")
	})
	t.Logf("the connection of the staging transaction of generation %d was ended; the scope grew by acme/tools, whose %s GitHub had not answered for", interrupted.generation, second)

	listing := testwait.Receive(t, "the retry's listing to reach its last page", r.front.held)
	listedSeq, listed := r.front.seenIn()
	if !listed {
		t.Fatalf("the retry's listing %d does not hold %s", listing, raced)
	}
	newer := r.setStatus(raced, "backlog")
	testwait.Eventually(t, "the daemon to apply the newer event of "+raced+" while the retry's listing is read", func() bool {
		var seq int64
		err := r.pool.QueryRow(t.Context(), `select status_seq from dispatch_issues where key = $1`, raced).Scan(&seq)
		return err == nil && seq == newer.LastSeq
	})
	release()
	t.Logf("the retry's listing %d read %s at Dispatch sequence %d; the person's move to backlog at %d was applied before the listing was staged",
		listing, raced, listedSeq, newer.LastSeq)

	r.recoveredAndAdmitted(t, first, second)
	r.trace.deadlineKept(t, "once the recovery finished")
	order, published, discarded, _, longest := r.trace.report()
	t.Logf("generations staged %v, published %+v, discarded by a changed listing %d, longest recovery work %v under a %s deadline",
		order, published, discarded, longest, r.trace.bound)
	if slices.ContainsFunc(published, func(p publishedGeneration) bool { return p.generation == interrupted.generation }) {
		t.Fatalf("the interrupted generation %d of the first scope was published: %+v", interrupted.generation, published)
	}
	if discarded < 1 || len(order) < 2 || order[1] == interrupted.generation {
		t.Fatalf("the retry with acme/tools added to the scope staged generations %v and discarded %d preparing generations; want the interrupted generation %d discarded and a new one staged",
			order, discarded, interrupted.generation)
	}
	retry := order[1]
	if i := slices.IndexFunc(published, func(p publishedGeneration) bool { return p.generation == retry }); i < 0 || published[i].staged != s.closed+s.tools {
		t.Fatalf("the retry's generation %d was published as %+v; want it published with its whole listing of %d closed issues on acme/widgets and acme/tools",
			retry, published, s.closed+s.tools)
	}
	if got := copied(t, r.pool, raced); got.status != "backlog" || got.statusSeq != newer.LastSeq {
		t.Fatalf("the copy holds %s at %q, sequence %d, after the retry's listing read it at %d; want the newer event's backlog at %d",
			raced, got.status, got.statusSeq, listedSeq, newer.LastSeq)
	}
	if done, _ := r.mirrored(t, s.closed+s.tools); done != s.closed+s.tools-1 {
		t.Fatalf("the copy holds %d of the %d closed issues as done; want every one but %s", done, s.closed+s.tools, raced)
	}
	starts := map[string]int{first: r.architectStarts(first), second: r.architectStarts(second)}
	if starts[first] != 1 || starts[second] != 1 {
		t.Fatalf("across the interrupted pass and its retry the architects started %v; want each eligible issue started once", starts)
	}

	r.restart()
	settled(t, r.d, fmt.Sprintf("hold %s and %s in their slots after the restart", first, second), func(s api.State) bool {
		return slices.Contains(s.Admission.Active, first) && slices.Contains(s.Admission.Active, second)
	})
	var preparing int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_generations where state = 'preparing'`).Scan(&preparing); err != nil {
		t.Fatal(err)
	}
	if preparing != 0 {
		t.Fatalf("%d recovery generations stay preparing after the restart; want none", preparing)
	}
	after := map[string]int{first: r.architectStarts(first), second: r.architectStarts(second)}
	if !maps_equal(after, starts) {
		t.Fatalf("after the restart the architects started %v; want the %v of the first run: a restart admits eligible work once", after, starts)
	}
	r.trace.deadlineKept(t, "after the restart")
	_, _, _, abandoned, _ := r.trace.report()
	t.Logf("the restart left starts at %v, %d generations preparing, %d discarded at boot, after %d listings in %s",
		after, preparing, abandoned, r.front.count(), time.Since(began).Round(time.Millisecond))
}

func maps_equal(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

type copyReleasesHold struct {
	record.Store
	mu      sync.Mutex
	release func(generation, left int64) heldCopy
	copies  []heldCopy
}

type heldCopy struct {
	Generation, Left int64
	Released, Clock  bool
}

func (c *copyReleasesHold) install(w *workflowRuntime) { c.Store, w.records = w.records, c }

func (c *copyReleasesHold) ReclaimDispatchRecovery(ctx context.Context, tx pgx.Tx, project string, limit int) (bool, error) {
	reclaimed, err := c.Store.ReclaimDispatchRecovery(ctx, tx, project, limit)
	if err != nil || !reclaimed {
		return reclaimed, err
	}
	var generation, left int64
	err = tx.QueryRow(ctx, `select g.id, count(r.key) from dispatch_recovery_generations g
		join dispatch_recovery_rows r on r.generation = g.id
		where g.project = $1 and g.state = 'published' group by g.id`, project).Scan(&generation, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return reclaimed, nil
	}
	if err != nil {
		return reclaimed, err
	}
	pg.OnCommit(ctx, func() {
		c.mu.Lock()
		release := c.release
		c.mu.Unlock()
		if release == nil {
			return
		}
		if copied := release(generation, left); copied.Generation != 0 {
			c.mu.Lock()
			c.copies = append(c.copies, copied)
			c.mu.Unlock()
		}
	})
	return reclaimed, nil
}

func (c *copyReleasesHold) released() (copies []heldCopy, all bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	all = len(c.copies) != 0
	for _, copied := range c.copies {
		all = all && copied.Released && copied.Left > 0
	}
	return append([]heldCopy(nil), c.copies...), all
}

func releaseTheHoldWhileTheRunCopies(t *testing.T) {
	const closed = 1500
	caughtUp := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 1 << 40, Idle: true}}
	parked := caughtUp.park()
	refresher := newRefresherFake()
	copying := &copyReleasesHold{}
	h := newHeldRecoveryWith(t, 100*time.Millisecond, time.Second, []func(*workflowRuntime){refresher.install, copying.install}, caughtUp)
	bound := h.w.reads().holdBound
	h.client.mu.Lock()
	for n := range closed {
		key := fmt.Sprintf("LEGION-7%04d", n)
		h.client.listed = append(h.client.listed, dispatch.IssueSummary{Key: key, Title: "Closed history " + key, Status: "done",
			Rank: "c" + key, LastSeq: 1, ResolvedRepo: "zeta/tools"})
	}
	h.client.mu.Unlock()
	copying.mu.Lock()
	copying.release = func(generation, left int64) heldCopy {
		if !h.admission.Held() {
			return heldCopy{}
		}
		copied := heldCopy{Generation: generation, Left: left, Clock: !h.heldSince().IsZero()}
		parked()
		copied.Released = testwait.Holds(10*time.Second, testwait.Poll, func() bool { return !h.admission.Held() })
		parked = caughtUp.park()
		return copied
	}
	copying.mu.Unlock()
	before := h.notices(t)
	h.behind(t, "LEGION-1961")
	h.serve()
	refresher.settle(t)
	if !recordsOn(h.w, "zeta/tools") {
		t.Fatal("zeta/tools not recorded on once GitHub answered and the recovery ran")
	}
	copies, released := copying.released()
	if !released {
		t.Fatalf("the runs of the recovery released their hold during the copy of a published generation with rows left as %+v, want every copy that found the hold to release it with rows of its %d closed issues left", copies, closed)
	}
	t.Logf("the poller released the recovery's hold while the run copied a published generation: %+v", copies)
	since := h.heldSince()
	if since.IsZero() {
		t.Fatal("no run of the recovery found its listing held with release waits to tell before the hold was released during its copy, want the hold's clock started")
	}
	if n := h.notices(t) - before; n != 0 {
		t.Fatalf("%d notices once the hold was released during the copy, want none before its %s bound", n, bound)
	}
	for refresher.Now().Before(since.Add(bound)) {
		if n := h.notices(t) - before; n != 0 {
			t.Fatalf("%d notices %s into a hold released during each copy, want none before its %s bound", n, refresher.Now().Sub(since), bound)
		}
		refresher.tick(t)
	}
	if got := refresher.Now().Sub(since); got != bound {
		t.Fatalf("the notice of a hold released during each copy came %s into the hold, want it at its %s bound", got, bound)
	}
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices once a hold released during each copy reached its %s bound = %d, want one", bound, n)
	}
	if later, _ := copying.released(); len(later) <= len(copies) {
		t.Fatalf("the hold was released during %d copies up to its bound, want the runs before the bound to release it during their copies too: %+v", len(later), later)
	}
	refresher.run(t, 500*time.Millisecond)
	if n := h.notices(t) - before; n != 1 {
		t.Fatalf("notices after the bound = %d, want the one notice at the bound", n)
	}
}
