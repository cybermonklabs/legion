//go:build twobuild

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const waitPlaces = 8

type waitLoad struct {
	busyIssues, closingIssues, quietIssues int
	editors, commenters                    int
	quietEvery                             time.Duration
	hold, slowHold                         time.Duration
	slowIssue                              bool
	web                                    bool
	moved                                  bool
	askers                                 int
	warm, measured                         time.Duration
}

func waitNumber(t *testing.T, name string, fallback int) int {
	t.Helper()
	text := os.Getenv("WAIT_NUMBERS_" + name)
	if text == "" {
		return fallback
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("WAIT_NUMBERS_%s=%q is no whole number", name, text)
	}
	return n
}

func waitLoadOf(t *testing.T) waitLoad {
	t.Helper()
	milliseconds := func(name string, fallback int) time.Duration {
		return time.Duration(waitNumber(t, name, fallback)) * time.Millisecond
	}
	return waitLoad{
		busyIssues: waitNumber(t, "BUSY_ISSUES", 12), closingIssues: waitNumber(t, "CLOSING_ISSUES", 2),
		quietIssues: waitNumber(t, "QUIET_ISSUES", 200),
		editors:     waitNumber(t, "EDITORS", 2), commenters: waitNumber(t, "COMMENTERS", 3),
		askers:     waitNumber(t, "ASKERS", 0),
		quietEvery: milliseconds("QUIET_EVERY_MS", 100),
		hold:       milliseconds("HOLD_MS", 100), slowHold: milliseconds("SLOW_HOLD_MS", 3_000),
		warm: milliseconds("WARM_MS", 5_000), measured: milliseconds("MEASURED_MS", 60_000),
	}
}

type waitIssue struct {
	key, artifact string
	editing       atomic.Bool
	revision      atomic.Int64
}

type waitServer struct {
	*dispatchProcess
	name  string
	build string
	held  bool
}

type waitWrite struct {
	server, group, kind string
	key, login          string
	keyError            string
	issue, artifact     string
	effect              string
	from                time.Time
	took                time.Duration
	outcome             string
	clientOK            bool
	definitiveRefusal   bool
	stopped             bool
	refusals            int
	timeouts            int
	attempts            int
	refusedAfter        time.Duration
}

type waitDrive struct {
	client *http.Client
	mu     sync.Mutex
	writes []waitWrite
}

type waitCLI struct {
	program string
	argv    []string
	homes   string
}

func newWaitCLI(t *testing.T, builds *twoBuilds) *waitCLI {
	t.Helper()
	cli := builds.currentCLI(t)
	return &waitCLI{program: cli.program(t), argv: cli.argv[1:], homes: t.TempDir()}
}

type waitCLIObservation struct {
	mu            sync.Mutex
	keys, logins  map[string]struct{}
	attempts      int
	timeouts      int
	refusals      int
	refusedAfter  time.Duration
	lastQueueFull bool
}

type waitCLIAttemptKey struct{}

type waitCLIAttempt struct {
	number   int
	at       time.Time
	answered atomic.Bool
}

func (w waitWrite) observes(request *http.Request) bool {
	issuePath := "/api/v1/issues/" + w.issue
	switch w.effect {
	case "comment":
		return request.Method == http.MethodPost && request.URL.Path == issuePath+"/comments"
	case "ask":
		return request.Method == http.MethodPost && request.URL.Path == issuePath+"/asks"
	case "edit":
		return request.Method == http.MethodPost && request.URL.Path == "/api/v1/artifacts/"+w.artifact+"/edits"
	case "status":
		return request.Method == http.MethodPatch && request.URL.Path == issuePath ||
			request.Method == http.MethodPost && request.URL.Path == issuePath+"/status-change"
	default:
		return false
	}
}

func (c *waitCLI) run(ctx context.Context, server *waitServer, observed *waitWrite, arguments ...string) (code int, said string) {
	home, err := os.MkdirTemp(c.homes, "home-")
	if err != nil {
		return -1, err.Error()
	}
	defer os.RemoveAll(home)
	target, err := url.Parse(server.url(""))
	if err != nil {
		return -1, err.Error()
	}
	seen := &waitCLIObservation{keys: map[string]struct{}{}, logins: map[string]struct{}{}}
	wanted := *observed
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
		request.SetURL(target)
	}}
	proxy.ModifyResponse = func(response *http.Response) error {
		attempt, ok := response.Request.Context().Value(waitCLIAttemptKey{}).(*waitCLIAttempt)
		if !ok {
			return nil
		}
		queueFull := false
		if response.StatusCode == http.StatusTooManyRequests {
			answer, err := io.ReadAll(response.Body)
			if err != nil {
				return err
			}
			_ = response.Body.Close()
			response.Body = io.NopCloser(bytes.NewReader(answer))
			var refusal struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(answer, &refusal)
			queueFull = refusal.Code == "EDIT_QUEUE_FULL"
		}
		seen.mu.Lock()
		defer seen.mu.Unlock()
		if attempt.number == seen.attempts {
			seen.lastQueueFull = queueFull
		}
		if queueFull {
			seen.refusals++
			seen.refusedAfter = max(seen.refusedAfter, time.Since(attempt.at))
		}
		attempt.answered.Store(true)
		return nil
	}
	forwarder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if wanted.observes(request) {
			key := request.Header.Get("Idempotency-Key")
			if unquoted, err := strconv.Unquote(key); err == nil {
				key = unquoted
			}
			seen.mu.Lock()
			seen.keys[key] = struct{}{}
			if login := request.Header.Get("X-Dispatch-User"); login != "" {
				seen.logins[login] = struct{}{}
			}
			seen.attempts++
			attempt := &waitCLIAttempt{number: seen.attempts, at: time.Now()}
			seen.lastQueueFull = false
			seen.mu.Unlock()
			request = request.WithContext(context.WithValue(request.Context(), waitCLIAttemptKey{}, attempt))
			defer func() {
				if !attempt.answered.Load() && request.Context().Err() != nil && ctx.Err() == nil {
					seen.mu.Lock()
					seen.timeouts++
					seen.mu.Unlock()
				}
			}()
		}
		proxy.ServeHTTP(w, request)
	}))
	defer forwarder.Close()
	cmd := exec.CommandContext(ctx, c.program, append(slices.Clone(c.argv), arguments...)...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_STATE_DIR=" + home, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + cliSession,
		"DISPATCH_URL=" + forwarder.URL, "DISPATCH_TOKEN=" + dispatchTestAgentToken}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	forwarder.Close()
	said = strings.Join(strings.Fields(output.String()), " ")
	seen.mu.Lock()
	keys := slices.Sorted(maps.Keys(seen.keys))
	logins := slices.Sorted(maps.Keys(seen.logins))
	if len(keys) == 1 && keys[0] != "" {
		observed.key = keys[0]
	} else {
		observed.keyError = fmt.Sprintf("command sent %d keys: %q", len(keys), keys)
		if len(keys) > 0 {
			observed.key = keys[0]
		}
	}
	if len(logins) == 1 {
		observed.login = logins[0]
	} else if len(logins) > 1 {
		observed.keyError = strings.TrimSpace(observed.keyError + fmt.Sprintf(" command sent %d logins: %q", len(logins), logins))
	}
	observed.attempts, observed.refusals = seen.attempts, seen.refusals
	observed.timeouts = seen.timeouts
	observed.refusedAfter, observed.definitiveRefusal = seen.refusedAfter, seen.lastQueueFull
	seen.mu.Unlock()
	observed.stopped = ctx.Err() != nil
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), said
	case err != nil:
		return -1, said + " " + err.Error()
	}
	return 0, said
}

func (d *waitDrive) command(ctx context.Context, cli *waitCLI, server *waitServer, group, kind string, issue *waitIssue, effect string, arguments ...string) (stored bool, said string) {
	write := waitWrite{server: server.name, group: group, kind: kind, issue: issue.key, artifact: issue.artifact, effect: effect, from: time.Now()}
	code, said := cli.run(ctx, server, &write, arguments...)
	write.clientOK = code == 0
	write.definitiveRefusal = write.definitiveRefusal && !write.clientOK
	write.outcome = "exit 0"
	if code != 0 {
		reason, _, _ := strings.Cut(said, ":")
		write.outcome = fmt.Sprintf("exit %d %.60s", code, reason)
		if write.definitiveRefusal {
			write.outcome += " after final EDIT_QUEUE_FULL"
		}
	}
	write.took = time.Since(write.from)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.writes = append(d.writes, write)
	return write.clientOK, said
}

func (d *waitDrive) commentByCommand(ctx context.Context, cli *waitCLI, server *waitServer, group string, issue *waitIssue) {
	body := server.name + " wrote " + uuid.NewString()
	d.command(ctx, cli, server, group, "comment command", issue, "comment", "comment", "--issue", issue.key, "--body", body)
}

func (d *waitDrive) askByCommand(ctx context.Context, cli *waitCLI, server *waitServer, group string, issue *waitIssue) {
	question := server.name + " asks " + uuid.NewString() + "?"
	d.command(ctx, cli, server, group, "ask command", issue, "ask", waitAskArguments(issue.key, question)...)
}

func waitAskArguments(issue, question string) []string {
	return []string{"ask", "--issue", issue, "--question", question, "--option", "Keep: it stays", "--option", "Drop: it goes"}
}

func waitStored(t *testing.T, database *store.Store, table, issue, body string) (rows int) {
	t.Helper()
	query := `select count(*) from comments where issue_key = $1 and body = $2`
	if table == "asks" {
		query = `select count(*) from asks where issue_key = $1 and question = $2`
	}
	if err := database.Pool.QueryRow(t.Context(), query, issue, body).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (d *waitDrive) editByCommand(ctx context.Context, cli *waitCLI, server *waitServer, group string, issue *waitIssue, mark string, revision int64) int64 {
	stored, _ := d.command(ctx, cli, server, group, "edit command", issue, "edit", "doc-edit", "--issue", issue.key,
		"--ops-json", fmt.Sprintf(`[{"op":"replace","find":%q,"with":%q}]`, waitMark(mark, revision), waitMark(mark, revision+1)))
	if stored {
		return revision + 1
	}
	text, err := server.tryDocumentText(ctx, issue.artifact)
	if err == nil && strings.Contains(text, waitMark(mark, revision+1)) {
		return revision + 1
	}
	return revision
}

func newWaitDrive() *waitDrive {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns, transport.MaxIdleConnsPerHost = 0, 1024
	return &waitDrive{client: &http.Client{Transport: transport}}
}

func (d *waitDrive) once(ctx context.Context, server *waitServer, method, path, body, key string) (status int, code string, pause time.Duration, err error) {
	request, err := http.NewRequestWithContext(ctx, method, server.url(path), strings.NewReader(body))
	if err != nil {
		return 0, "", 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	request.Header.Set("Idempotency-Key", strconv.Quote(key))
	response, err := d.client.Do(request)
	if err != nil {
		return 0, "", 0, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, "", 0, err
	}
	if response.StatusCode >= 300 {
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(answer, &refusal)
		code = refusal.Code
	}
	pause = time.Second
	if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil {
		pause = time.Duration(seconds) * time.Second
	}
	return response.StatusCode, code, pause, nil
}

func (d *waitDrive) write(ctx context.Context, server *waitServer, group, kind string, from time.Time, issue *waitIssue, effect, method, path, body string) bool {
	write := waitWrite{server: server.name, group: group, kind: kind, from: from, issue: issue.key, effect: effect, login: dispatchTestLogin, key: uuid.Must(uuid.NewV7()).String()}
	key := write.key
	for {
		sent := time.Now()
		write.attempts++
		status, code, pause, err := d.once(ctx, server, method, path, body, key)
		write.definitiveRefusal = false
		if err == nil && status == http.StatusTooManyRequests && code == "EDIT_QUEUE_FULL" {
			write.refusals++
			write.refusedAfter = max(write.refusedAfter, time.Since(sent))
			write.definitiveRefusal = true
			if clock.Real().Sleep(ctx, pause) == nil {
				continue
			}
			write.stopped = true
			write.outcome = "429 EDIT_QUEUE_FULL"
		} else if err != nil {
			write.outcome = "no answer"
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				write.stopped = true
				write.outcome = "no answer when the run ended"
			}
		} else {
			write.clientOK = status < 300
			write.outcome = strings.TrimSpace(strconv.Itoa(status) + " " + code)
		}
		write.took = time.Since(from)
		d.mu.Lock()
		d.writes = append(d.writes, write)
		d.mu.Unlock()
		return write.clientOK
	}
}

func (d *waitDrive) comment(ctx context.Context, server *waitServer, group string, from time.Time, issue *waitIssue) bool {
	return d.write(ctx, server, group, "comment", from, issue, "comment", http.MethodPost, "/api/v1/issues/"+issue.key+"/comments",
		fmt.Sprintf(`{"body":"%s wrote at %s"}`, server.name, from.Format(time.RFC3339Nano)))
}

func (d *waitDrive) ask(ctx context.Context, server *waitServer, group string, from time.Time, issue *waitIssue) bool {
	return d.write(ctx, server, group, "ask", from, issue, "ask", http.MethodPost, "/api/v1/issues/"+issue.key+"/asks",
		fmt.Sprintf(`{"question":"%s asks at %s?","options":[{"label":"Keep"},{"label":"Drop"}]}`, server.name, from.Format(time.RFC3339Nano)))
}

func (d *waitDrive) edit(ctx context.Context, server *waitServer, group, kind string, from time.Time, issue *waitIssue, mark string, revision int64) bool {
	return d.write(ctx, server, group, kind, from, issue, "edit", http.MethodPost, "/api/v1/artifacts/"+issue.artifact+"/edits",
		fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, waitMark(mark, revision), waitMark(mark, revision+1)))
}

func (d *waitDrive) status(ctx context.Context, server *waitServer, group string, from time.Time, issue *waitIssue, status string) bool {
	return d.write(ctx, server, group, "status "+status, from, issue, "status", http.MethodPatch, "/api/v1/issues/"+issue.key,
		fmt.Sprintf(`{"status":%q}`, status))
}

func waitMark(mark string, revision int64) string {
	return fmt.Sprintf("Line %s holds revision %07d here.", mark, revision)
}

func waitSpec(marks ...string) string {
	lines := make([]string, len(marks))
	for i, mark := range marks {
		lines[i] = waitMark(mark, 0)
	}
	return strings.Join(lines, "\n\n") + "\n"
}

func createWaitIssues(t *testing.T, server *waitServer, project, title string, n int, marks ...string) []*waitIssue {
	t.Helper()
	issues := make([]*waitIssue, n)
	failures := make([]error, n)
	var creating sync.WaitGroup
	slots := make(chan struct{}, 6)
	for i := range issues {
		creating.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			key, artifact, err := server.tryCreateIssueIn(project, fmt.Sprintf("%s %03d", title, i), waitSpec(marks...))
			issues[i], failures[i] = &waitIssue{key: key, artifact: artifact}, err
		})
	}
	creating.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	return issues
}

func installWaitHolds(t *testing.T, database *store.Store, holds map[string]time.Duration, slowEdits map[string]time.Duration) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		create table wait_numbers_holds (issue_key text primary key, comment_s float8 not null, edit_s float8 not null);
		grant select on wait_numbers_holds to public;
		create function wait_numbers_hold() returns trigger language plpgsql as $hold$
		declare
			held float8;
			owner_key text;
		begin
			if current_setting('wait_numbers.held', true) = pg_current_xact_id()::text then
				return new;
			end if;
			if tg_table_name in ('comments', 'asks') then
				select comment_s into held from public.wait_numbers_holds where issue_key = new.issue_key;
			else
				select a.issue_key into owner_key from public.artifacts a where a.id = new.artifact_id;
				select edit_s into held from public.wait_numbers_holds where issue_key = owner_key;
			end if;
			if held > 0 then
				perform set_config('wait_numbers.held', pg_current_xact_id()::text, true);
				perform pg_sleep(held);
			end if;
			return new;
		end
		$hold$;
		create trigger wait_numbers_hold before insert on comments for each row execute function wait_numbers_hold();
		create trigger wait_numbers_hold before insert on doc_updates for each row execute function wait_numbers_hold();
		create trigger wait_numbers_hold before insert on asks for each row execute function wait_numbers_hold();
	`); err != nil {
		t.Fatalf("install the holds: %v", err)
	}
	for key, hold := range holds {
		edit := cmp.Or(slowEdits[key], hold)
		if _, err := database.Pool.Exec(ctx, `insert into wait_numbers_holds values ($1, $2, $3)`, key, hold.Seconds(), edit.Seconds()); err != nil {
			t.Fatalf("record the hold of %s: %v", key, err)
		}
	}
}

type waitPeak struct {
	n     int
	at    time.Duration
	names string
}

type waitLane struct {
	samples                                  int
	owner, before, any, shared, transactions waitPeak
	ownerSum                                 int
	byOwner                                  map[int]int
}

type waitAtLock struct {
	server string
	took   time.Duration
}

type waitSampler struct {
	conn   *pgx.Conn
	start  time.Time
	lanes  map[string]*waitLane
	waits  map[string]waitAtLock
	failed error
	done   chan struct{}
}

const waitSampleEvery = time.Second

func (p *waitPeak) see(n int, at time.Duration, names map[string]int) {
	if n <= p.n {
		return
	}
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		parts = append(parts, fmt.Sprintf("%d %s", names[name], name))
	}
	p.n, p.at, p.names = n, at, strings.Join(parts, ", ")
}

func startWaitSampler(t *testing.T, ctx context.Context, url string, servers []*waitServer) *waitSampler {
	t.Helper()
	config, err := store.ConnConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	sampler := &waitSampler{conn: conn, start: time.Now(), lanes: map[string]*waitLane{},
		waits: map[string]waitAtLock{}, done: make(chan struct{})}
	for _, server := range servers {
		sampler.lanes[server.name] = &waitLane{byOwner: map[int]int{}}
	}
	go func() {
		defer close(sampler.done)
		defer conn.Close(context.WithoutCancel(ctx))
		for ctx.Err() == nil {
			if err := sampler.sample(ctx); err != nil {
				if ctx.Err() == nil {
					sampler.failed = err
				}
				return
			}
			_ = clock.Real().Sleep(ctx, waitSampleEvery)
		}
	}()
	return sampler
}

type waitBackend struct {
	user, name, waitID   string
	inTransaction        bool
	waits, before, owner bool
	took                 float64
}

func (s *waitSampler) sample(ctx context.Context) error {
	rows, err := s.conn.Query(ctx, `
		select a.usename::text, coalesce(a.application_name, ''),
			coalesce(max(a.pid || ' ' || l.waitstart), ''),
			a.xact_start is not null,
			count(l.pid) > 0,
			coalesce(bool_or(l.locktype = 'advisory' and l.classid <> $1::int::oid and l.objsubid = 2), false),
			coalesce(bool_or(l.locktype = 'advisory' and l.classid = $1::int::oid and l.objsubid = 2), false),
			coalesce(max(extract(epoch from clock_timestamp() - l.waitstart)), 0)::float8
		from pg_stat_activity a
		left join pg_locks l on l.pid = a.pid and not l.granted
		where a.datname = current_database() and a.backend_type = 'client backend' and a.pid <> pg_backend_pid()
		group by a.pid, a.usename, a.application_name, a.xact_start`, store.OwnerLockNamespace)
	if err != nil {
		return err
	}
	backends, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitBackend, error) {
		var b waitBackend
		err := row.Scan(&b.user, &b.name, &b.waitID, &b.inTransaction, &b.waits, &b.before, &b.owner, &b.took)
		return b, err
	})
	if err != nil {
		return err
	}
	at := time.Since(s.start)
	type tally struct{ owner, before, any, shared, transactions map[string]int }
	tallies := map[string]*tally{}
	for name := range s.lanes {
		tallies[name] = &tally{map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}}
	}
	for _, b := range backends {
		one := tallies[b.user]
		if one == nil {
			continue
		}
		pool := cmp.Or(b.name, "shared pool")
		if b.name == "" {
			one.shared[pool]++
			if b.inTransaction {
				one.transactions[pool]++
			}
		}
		if b.waits {
			one.any[pool]++
		}
		if b.owner || b.before {
			one.before[pool]++
		}
		if b.owner {
			one.owner[pool]++
			if b.waitID != "" {
				s.waits[b.waitID] = waitAtLock{server: b.user, took: time.Duration(b.took * float64(time.Second))}
			}
		}
	}
	total := func(names map[string]int) (n int) {
		for _, one := range names {
			n += one
		}
		return n
	}
	for name, one := range tallies {
		lane := s.lanes[name]
		lane.samples++
		waiting := total(one.before)
		lane.ownerSum += waiting
		lane.byOwner[waiting]++
		lane.before.see(waiting, at, one.before)
		lane.owner.see(total(one.owner), at, one.owner)
		lane.any.see(total(one.any), at, one.any)
		lane.shared.see(total(one.shared), at, one.shared)
		lane.transactions.see(total(one.transactions), at, one.transactions)
	}
	return nil
}

func (s *waitSampler) report(t *testing.T, servers []*waitServer, contended bool) {
	t.Helper()
	if s.failed != nil {
		t.Errorf("the sampler stopped: %v", s.failed)
	}
	for _, server := range servers {
		lane := s.lanes[server.name]
		if lane.samples == 0 {
			t.Errorf("no sample of %s", server.name)
			continue
		}
		over := 0
		for n, samples := range lane.byOwner {
			if n > waitPlaces {
				over += samples
			}
		}
		var longest time.Duration
		counted, late, slow := 0, 0, 0
		for _, wait := range s.waits {
			if wait.server != server.name {
				continue
			}
			counted++
			longest = max(longest, wait.took)
			if wait.took > 2*time.Second {
				late++
			}
			if wait.took > 10*time.Second {
				slow++
			}
		}
		t.Logf("NUMBERS connections %s (%s): most waiting at an item's lock or one before it %d at %.1fs [%s]; mean %.1f; over %d in %.0f%% of %d samples; most at an item's lock alone %d; most waiting at any lock %d [%s]; shared pool: most open %d, most in a transaction %d",
			server.name, server.build, lane.before.n, lane.before.at.Seconds(), lane.before.names,
			float64(lane.ownerSum)/float64(lane.samples), waitPlaces, 100*float64(over)/float64(lane.samples), lane.samples,
			lane.owner.n, lane.any.n, lane.any.names, lane.shared.n, lane.transactions.n)
		t.Logf("NUMBERS waits at an item's lock %s (%s): seen %d, over 2 s %d, over 10 s %d, longest %.2fs",
			server.name, server.build, counted, late, slow, longest.Seconds())
		if contended && lane.before.n == 0 {
			t.Errorf("%s (%s) had no connection waiting at an item's lock or one before it in any sample, so this load measured no wait", server.name, server.build)
		}
		if server.held && lane.before.n > waitPlaces {
			t.Errorf("%s (%s) had %d connections waiting at an item's lock or one before it, want at most %d", server.name, server.build, lane.before.n, waitPlaces)
		}
	}
}

func waitQuantile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))]
}

func (d *waitDrive) report(t *testing.T, servers []*waitServer) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	type cell struct{ server, group, kind string }
	cells := map[cell][]waitWrite{}
	for _, write := range d.writes {
		for _, kind := range []string{write.kind, "all"} {
			at := cell{write.server, write.group, kind}
			cells[at] = append(cells[at], write)
		}
	}
	for _, server := range servers {
		for _, at := range slices.SortedFunc(maps.Keys(cells), func(a, b cell) int {
			return cmp.Or(cmp.Compare(a.group, b.group), cmp.Compare(a.kind, b.kind))
		}) {
			if at.server != server.name {
				continue
			}
			var took []time.Duration
			outcomes := map[string]int{}
			late, slow, refused, refusals, timeouts, attempts := 0, 0, 0, 0, 0, 0
			var refusedAfter time.Duration
			for _, write := range cells[at] {
				took = append(took, write.took)
				outcomes[write.outcome]++
				if write.took > 2*time.Second {
					late++
				}
				if write.took > 10*time.Second {
					slow++
				}
				if write.refusals > 0 {
					refused++
				}
				refusals += write.refusals
				timeouts += write.timeouts
				attempts += write.attempts
				refusedAfter = max(refusedAfter, write.refusedAfter)
			}
			slices.Sort(took)
			t.Logf("NUMBERS writes %s (%s) %s, %s: %d submitted including warm-up, attempts %d, client timeouts %d, p50 %.3fs p95 %.3fs p99 %.3fs longest %.3fs; over 2 s %d, over 10 s %d; refused %d in %d answers, longest before a refusal %.2fs; outcomes %v",
				server.name, server.build, at.group, at.kind, len(took), attempts, timeouts, waitQuantile(took, .5).Seconds(), waitQuantile(took, .95).Seconds(),
				waitQuantile(took, .99).Seconds(), took[len(took)-1].Seconds(), late, slow, refused, refusals, refusedAfter.Seconds(), outcomes)
		}
	}
}

func reportWaitSeries(t *testing.T, servers []*waitServer) {
	t.Helper()
	wanted := regexp.MustCompile(cmp.Or(os.Getenv("WAIT_NUMBERS_SERIES"), `(owner|turn).*wait|wait.*(owner|turn)|owner_turn_places_in_use|overload_refusals|settlements?_(running|waiting|owed)`))
	for _, server := range servers {
		answer, err := server.tryCall(http.MethodGet, "/metrics", "", http.StatusOK)
		if err != nil {
			t.Errorf("read the series of %s: %v", server.name, err)
			continue
		}
		found := 0
		for line := range strings.SplitSeq(string(answer), "\n") {
			if !strings.HasPrefix(line, "#") && wanted.MatchString(line) {
				found++
				t.Logf("NUMBERS series %s (%s): %s", server.name, server.build, line)
			}
		}
		if found == 0 {
			t.Logf("NUMBERS series %s (%s): none of its own", server.name, server.build)
		}
	}
}

func waitUserURL(t *testing.T, database *store.Store, databaseURL, name string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the database URL does not parse")
	}
	password, _ := parsed.User.Password()
	password = cmp.Or(password, "wait-numbers")
	var statement string
	if err := database.Pool.QueryRow(t.Context(), `select format('create role %I login superuser password %L', $1::text, $2::text)`, name, password).Scan(&statement); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("create the database user %s: %v", name, err)
	}
	parsed.User = url.UserPassword(name, password)
	return parsed.String()
}

func waitProcessEnv() map[string]string {
	return map[string]string{"GOMAXPROCS": "4", "DISPATCH_ROLES": "api,rooms", "DISPATCH_TEST_SETTLE_DELAY": "30m"}
}

func startWaitCurrent(t *testing.T, builds *twoBuilds, name string) *waitServer {
	t.Helper()
	name += "_" + uuid.NewString()[:8]
	process := builds.launchCurrent(t, waitUserURL(t, builds.database, builds.databaseURL(t), name), waitProcessEnv())
	waitTwoBuildReady(t, process)
	requireProductionPools(t, process.budget, "the run counts the connections that wait in one process")
	return &waitServer{dispatchProcess: process, name: name, build: "this build", held: true}
}

func startWaitPrevious(t *testing.T, builds *twoBuilds, name string) *waitServer {
	t.Helper()
	name += "_" + uuid.NewString()[:8]
	options := builds.options(waitProcessEnv())
	options.WebDist = builds.build.path("web")
	process := builds.build.executable().start(t, waitUserURL(t, builds.database, builds.databaseURL(t), name), options)
	waitTwoBuildHealthy(t, process)
	return &waitServer{dispatchProcess: process, name: name, build: "previous release " + builds.build.commit[:8]}
}

func runWaitLoad(t *testing.T, builds *twoBuilds, load waitLoad, servers ...*waitServer) {
	t.Helper()
	var cli *waitCLI
	var web *waitWeb
	if load.web {
		web = newWaitWeb(t)
	} else if load.slowIssue || load.moved {
		cli = newWaitCLI(t, builds)
	}
	project := uniqueProjectKey(t, "WAI")
	servers[0].createProject(t, project, "Waits")
	var marks []string
	for _, server := range servers {
		for i := range load.editors {
			marks = append(marks, fmt.Sprintf("%s-%d", server.name, i))
		}
	}
	busy := createWaitIssues(t, servers[0], project, "Busy", load.busyIssues, marks...)
	quiet := createWaitIssues(t, servers[0], project, "Quiet", load.quietIssues, "quiet")
	holds, slow := map[string]time.Duration{}, map[string]time.Duration{}
	for _, issue := range busy {
		holds[issue.key] = load.hold
	}
	if load.slowIssue {
		slow[busy[0].key] = load.slowHold
		if load.moved {
			holds[busy[0].key] = load.slowHold
		}
	}
	installWaitHolds(t, builds.database, holds, slow)
	installWaitAudit(t, builds.database)
	t.Logf("NUMBERS load: %+v", load)

	drive := newWaitDrive()
	t.Cleanup(drive.client.CloseIdleConnections)
	writing, stopWriting := context.WithTimeout(t.Context(), load.warm+load.measured)
	defer stopWriting()
	answering, stopAnswering := context.WithTimeout(t.Context(), load.warm+load.measured+90*time.Second)
	defer stopAnswering()
	sampling, stopSampling := context.WithCancel(t.Context())
	defer stopSampling()
	sampler := startWaitSampler(t, sampling, builds.databaseURL(t), servers)

	var writers sync.WaitGroup
	for index, issue := range busy {
		closing := index >= load.busyIssues-load.closingIssues
		group := "busy"
		switch {
		case closing:
			group = "busy, closing"
		case load.slowIssue && index == 0:
			group = "busy, slow issue"
		}
		for turn, server := range servers {
			if load.slowIssue && !load.moved && index == 0 {
				var person *waitWebPerson
				if web != nil {
					person = web.person(t, answering)
				}
				writers.Go(func() {
					statuses := [2]string{"in_progress", "todo"}
					if turn%2 != 0 {
						statuses = [2]string{"testing", "backlog"}
					}
					for n := 0; writing.Err() == nil; n++ {
						status := statuses[n%len(statuses)]
						if person != nil {
							drive.webWrite(answering, person, server, group, "status web", time.Now(), issue, "status",
								http.MethodPatch, "/api/v1/issues/"+issue.key, fmt.Sprintf(`{"status":%q}`, status))
						} else {
							drive.command(answering, cli, server, group, "status command", issue, "status",
								"issue-update", "--issue", issue.key, "--status", status)
						}
					}
				})
			}
			for i := range load.editors {
				mark := fmt.Sprintf("%s-%d", server.name, i)
				switch {
				case load.slowIssue && index == 0:
					var person *waitWebPerson
					if web != nil {
						person = web.person(t, answering)
					}
					writers.Go(func() {
						for revision := int64(0); writing.Err() == nil; {
							if person != nil {
								from := time.Now()
								ok := drive.webWrite(answering, person, server, group, "edit web", from, issue, "edit", http.MethodPost,
									"/api/v1/artifacts/"+issue.artifact+"/edits",
									fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, waitMark(mark, revision), waitMark(mark, revision+1)))
								if ok {
									revision++
								} else if text, err := server.tryDocumentText(answering, issue.artifact); err == nil && strings.Contains(text, waitMark(mark, revision+1)) {
									revision++
								}
							} else {
								revision = drive.editByCommand(answering, cli, server, group, issue, mark, revision)
							}
						}
					})
				case !closing:
					writers.Go(func() {
						for revision := int64(0); writing.Err() == nil; {
							if drive.edit(answering, server, group, "edit", time.Now(), issue, mark, revision) {
								revision++
								continue
							}
							_ = clock.Real().Sleep(writing, 200*time.Millisecond)
						}
					})
				case i == 0 && turn == index%len(servers):
					writers.Go(func() {
						for revision := int64(0); writing.Err() == nil; {
							if drive.edit(answering, server, group, "edit", time.Now(), issue, mark, revision) {
								revision++
							}
							drive.status(answering, server, group, time.Now(), issue, "done")
							drive.status(answering, server, group, time.Now(), issue, "todo")
						}
					})
				}
			}
			byCommand := func(i, quarter int) bool {
				return load.slowIssue && index == 0 || load.moved && i == 0 && index%4 == quarter
			}
			for i := range load.askers {
				var person *waitWebPerson
				if web != nil && byCommand(i, 1) {
					person = web.person(t, answering)
				}
				writers.Go(func() {
					for writing.Err() == nil {
						if byCommand(i, 1) {
							if person != nil {
								from := time.Now()
								drive.webWrite(answering, person, server, group, "ask web", from, issue, "ask", http.MethodPost,
									"/api/v1/issues/"+issue.key+"/asks",
									fmt.Sprintf(`{"question":%q,"options":[{"label":"Keep"},{"label":"Drop"}]}`, server.name+" asks "+uuid.NewString()+"?"))
							} else {
								drive.askByCommand(answering, cli, server, group, issue)
							}
							continue
						}
						if !drive.ask(answering, server, group, time.Now(), issue) {
							_ = clock.Real().Sleep(writing, 200*time.Millisecond)
						}
					}
				})
			}
			for i := range load.commenters {
				var person *waitWebPerson
				if web != nil && byCommand(i, 2) {
					person = web.person(t, answering)
				}
				writers.Go(func() {
					for writing.Err() == nil {
						if byCommand(i, 2) {
							if person != nil {
								drive.webWrite(answering, person, server, group, "comment web", time.Now(), issue, "comment", http.MethodPost,
									"/api/v1/issues/"+issue.key+"/comments", fmt.Sprintf(`{"body":%q}`, server.name+" wrote "+uuid.NewString()))
							} else {
								drive.commentByCommand(answering, cli, server, group, issue)
							}
							continue
						}
						if !drive.comment(answering, server, group, time.Now(), issue) {
							_ = clock.Real().Sleep(writing, 200*time.Millisecond)
						}
					}
				})
			}
		}
	}
	for turn, server := range servers {
		writers.Go(func() { driveQuiet(writing, answering, drive, server, quiet, turn, len(servers), load.quietEvery) })
	}
	writers.Wait()
	stopSampling()
	<-sampler.done
	sampler.report(t, servers, load.busyIssues > 0)
	drive.report(t, servers)
	draining, stopDrain := context.WithTimeout(t.Context(), 20*time.Second)
	defer stopDrain()
	drive.verifyStorage(t, builds.database, servers, load.slowIssue, draining)
	reportWaitSeries(t, servers)
}

func driveQuiet(writing, answering context.Context, drive *waitDrive, server *waitServer, quiet []*waitIssue, turn, turns int, every time.Duration) {
	var sent sync.WaitGroup
	defer sent.Wait()
	began := time.Now()
	for n := 0; ; n++ {
		due := began.Add(time.Duration(n) * every)
		if clock.Real().Sleep(writing, time.Until(due)) != nil {
			return
		}
		issue := quiet[(n*turns+turn)%len(quiet)]
		sent.Go(func() {
			if n%3 == 0 && issue.editing.CompareAndSwap(false, true) {
				defer issue.editing.Store(false)
				if drive.edit(answering, server, "quiet", "edit", due, issue, "quiet", issue.revision.Load()) {
					issue.revision.Add(1)
				}
				return
			}
			drive.comment(answering, server, "quiet", due, issue)
		})
	}
}

func waitMovedLoad(t *testing.T) waitLoad {
	load := waitLoadOf(t)
	load.moved, load.editors, load.closingIssues = true, 0, 0
	load.askers = max(load.askers, 2)
	return load
}

func TestWaitNumbersOfMovedWritesOnTwoProcesses(t *testing.T) {
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	runWaitLoad(t, builds, waitMovedLoad(t), startWaitCurrent(t, builds, "wn_a"), startWaitCurrent(t, builds, "wn_b"))
}

func TestWaitNumbersOfMovedWritesBesideThePreviousRelease(t *testing.T) {
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	load := waitMovedLoad(t)
	load.slowIssue = true
	load.measured = max(load.measured, 2*time.Minute)
	runWaitLoad(t, builds, load, startWaitPrevious(t, builds, "wn_old"), startWaitCurrent(t, builds, "wn_new"))
}

func TestWaitNumbersOfSlowEditsOnTwoProcesses(t *testing.T) {
	for _, web := range []bool{false, true} {
		client := "command"
		if web {
			client = "web"
		}
		t.Run(client, func(t *testing.T) {
			builds := newTwoBuilds(t)
			dispatchSlots.reserve(t, 2)
			load := waitLoadOf(t)
			load.web = web
			load.busyIssues, load.closingIssues, load.slowIssue = 1, 0, true
			load.measured = max(load.measured, 2*time.Minute)
			runWaitLoad(t, builds, load, startWaitCurrent(t, builds, "wn_a"), startWaitCurrent(t, builds, "wn_b"))
		})
	}
}

func TestWaitNumbersOfSlowMovedWritesOnTwoProcesses(t *testing.T) {
	for _, web := range []bool{false, true} {
		client := "command"
		if web {
			client = "web"
		}
		t.Run(client, func(t *testing.T) {
			builds := newTwoBuilds(t)
			dispatchSlots.reserve(t, 2)
			load := waitMovedLoad(t)
			load.web, load.slowIssue = web, true
			load.measured = max(load.measured, 2*time.Minute)
			runWaitLoad(t, builds, load, startWaitCurrent(t, builds, "wn_a"), startWaitCurrent(t, builds, "wn_b"))
		})
	}
}

func TestWaitNumbersOfTheFullLoadReported(t *testing.T) {
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	servers := []*waitServer{startWaitCurrent(t, builds, "wn_a"), startWaitCurrent(t, builds, "wn_b")}
	runWaitLoad(t, builds, waitLoadOf(t), servers...)
}

type waitCommand struct {
	server   string
	table    string
	at, took time.Duration
	body     string
	code     int
	said     string
	stored   int
}

func TestWaitNumbersOverOneLongHold(t *testing.T) {
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	load := waitLoadOf(t)
	servers := []*waitServer{startWaitCurrent(t, builds, "wn_a"), startWaitCurrent(t, builds, "wn_b")}
	project := uniqueProjectKey(t, "WAI")
	servers[0].createProject(t, project, "Waits")
	held := createWaitIssues(t, servers[0], project, "Held", 1, "held")[0]
	quiet := createWaitIssues(t, servers[0], project, "Quiet", load.quietIssues, "quiet")
	installWaitAudit(t, builds.database)
	cli := newWaitCLI(t, builds)
	hold := time.Duration(waitNumber(t, "LONG_HOLD_MS", 44_000)) * time.Millisecond
	every := time.Duration(waitNumber(t, "COMMAND_EVERY_MS", 4_000)) * time.Millisecond
	each := waitNumber(t, "COMMANDS_EACH", 2)
	t.Logf("NUMBERS long hold: %v of one issue's lock; each process gets %d dispatch comment commands every %v", hold, each, every)

	config, err := store.ConnConfig(builds.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.WithoutCancel(t.Context()))
	tx, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.LetSitIdle(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(t.Context(), tx, store.IssueOwner(held.key)); err != nil {
		t.Fatal(err)
	}

	drive := newWaitDrive()
	t.Cleanup(drive.client.CloseIdleConnections)
	began := time.Now()
	sampling, stopSampling := context.WithCancel(t.Context())
	defer stopSampling()
	sampler := startWaitSampler(t, sampling, builds.databaseURL(t), servers)
	writing, stopWriting := context.WithTimeout(t.Context(), hold)
	defer stopWriting()
	answering, stopAnswering := context.WithTimeout(t.Context(), hold+2*time.Minute)
	defer stopAnswering()

	var running sync.WaitGroup
	for turn, server := range servers {
		running.Go(func() { driveQuiet(writing, answering, drive, server, quiet, turn, len(servers), load.quietEvery) })
	}
	var mu sync.Mutex
	var commands []*waitCommand
	for due := time.Duration(0); due < hold; due += every {
		for _, server := range servers {
			for i := range each {
				running.Go(func() {
					if clock.Real().Sleep(answering, time.Until(began.Add(due))) != nil {
						return
					}
					command := &waitCommand{server: server.name, table: "comments", at: due, body: fmt.Sprintf("held %s %v %d", server.name, due, i)}
					arguments := []string{"comment", "--issue", held.key, "--body", command.body}
					if i%2 == 1 {
						command.table, command.body = "asks", command.body+"?"
						arguments = waitAskArguments(held.key, command.body)
					}
					write := waitWrite{server: server.name, group: "busy, long hold", kind: command.table + " command",
						issue: held.key, effect: strings.TrimSuffix(command.table, "s"), from: time.Now()}
					command.code, command.said = cli.run(answering, server, &write, arguments...)
					command.took = time.Since(write.from)
					write.took, write.outcome = command.took, fmt.Sprintf("exit %d", command.code)
					write.clientOK = command.code == 0
					write.definitiveRefusal = write.definitiveRefusal && !write.clientOK
					if write.definitiveRefusal {
						write.outcome += " EDIT_QUEUE_FULL"
					}
					drive.mu.Lock()
					drive.writes = append(drive.writes, write)
					drive.mu.Unlock()
					mu.Lock()
					commands = append(commands, command)
					mu.Unlock()
				})
			}
		}
	}
	if err := clock.Real().Sleep(t.Context(), time.Until(began.Add(hold))); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	released := time.Since(began)
	running.Wait()
	stopSampling()
	<-sampler.done

	slices.SortFunc(commands, func(a, b *waitCommand) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.body, b.body))
	})
	failed, lost, twice := 0, 0, 0
	for _, command := range commands {
		command.stored = waitStored(t, builds.database, command.table, held.key, command.body)
		said := command.said
		if command.code != 0 {
			failed++
			if command.stored > 0 {
				lost++
			}
		} else {
			said = ""
		}
		if command.stored > 1 {
			twice++
		}
		if command.code == 0 && command.stored != 1 {
			t.Errorf("a command that said it succeeded stored its row %d times: %s", command.stored, command.body)
		}
		t.Logf("NUMBERS command %s started %4.0fs, took %5.1fs, exit %d, stored %d %.300s", command.server, command.at.Seconds(), command.took.Seconds(), command.code, command.stored, said)
	}
	t.Logf("NUMBERS commands: %d started during a hold of %.1fs, %d failed after their last attempt, %d of those stored their comment all the same, %d stored it twice",
		len(commands), released.Seconds(), failed, lost, twice)
	draining, stopDrain := context.WithTimeout(t.Context(), 20*time.Second)
	defer stopDrain()
	drive.verifyStorage(t, builds.database, servers, false, draining)
	sampler.report(t, servers, true)
	drive.report(t, servers)
	reportWaitSeries(t, servers)
}
