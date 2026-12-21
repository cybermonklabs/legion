package sessionproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// TestSessionProxyLive is opt-in and selected alone (TestMain). LIVE.md gives the procedure: a
// preflight, the control without rounds, then the run with rounds, each after a quiet interval.
// No client reconnects, and no query reads session data.
func TestSessionProxyLive(t *testing.T) {
	if os.Getenv("LEGION_SESSIONPROXY_LIVE") != "1" {
		t.Skip("set LEGION_SESSIONPROXY_LIVE=1 and select this test alone; see LIVE.md")
	}
	required := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required", name)
		}
		return value
	}
	instance := required("LEGION_SESSIONPROXY_INSTANCE")
	account := required("LEGION_SESSIONPROXY_ACCOUNT")
	database := required("LEGION_SESSIONPROXY_DATABASE")
	mode := required("LEGION_SESSIONPROXY_MODE")
	login, ok := ompsessions.ServiceAccountLogin(account)
	if !ok {
		t.Fatal("LEGION_SESSIONPROXY_ACCOUNT must be a service account email")
	}
	schedule, ok := liveScheduleFor(mode)
	if !ok {
		t.Fatal("LEGION_SESSIONPROXY_MODE must be preflight, control or rounds")
	}
	parts := strings.Split(instance, ":")
	if len(parts) != 3 {
		t.Fatal("LEGION_SESSIONPROXY_INSTANCE must be project:region:instance")
	}
	var quietSince time.Time
	if mode != "preflight" {
		var err error
		if quietSince, err = time.Parse(time.RFC3339Nano, required("LEGION_SESSIONPROXY_QUIET_SINCE")); err != nil {
			t.Fatal("LEGION_SESSIONPROXY_QUIET_SINCE must be an RFC 3339 time")
		}
	}
	// The end, the log reads after it, and the checks before Start.
	budget := schedule.end + 20*time.Minute
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < budget {
		t.Fatalf("test deadline must leave %s; see LIVE.md for each mode's -test.timeout", budget)
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()

	creds, err := google.FindDefaultCredentials(ctx, cloudPlatformScope)
	if err != nil {
		t.Fatalf("the pod's credentials: %v", err)
	}
	reads := oauth2.NewClient(ctx, creds.TokenSource)
	poolers, err := livePoolerCount(ctx, reads, parts[0], parts[2])
	if err != nil {
		t.Fatalf("read the instance's pooler count: %v", err)
	}
	fmt.Printf("instance=%s pooler_count=%d\n", instance, poolers)
	if poolers != livePoolers {
		t.Fatalf("stop: the instance has %d poolers, want %d; no run started", poolers, livePoolers)
	}
	logs := liveLogReader{client: reads, project: parts[0], databaseID: parts[0] + ":" + parts[2], login: login, database: database}
	checked := time.Now()
	last, lastLine, err := logs.lastSignIn(ctx, checked)
	if err != nil {
		t.Fatalf("read the login's last backend sign-in: %v", err)
	}
	fmt.Printf("quiet_since=%s last_backend_signin=%s checked=%s\n", liveStamp(quietSince), liveStamp(last), checked.UTC().Format(time.RFC3339Nano))
	if lastLine != "" {
		fmt.Printf("last_backend_signin_line %s\n", lastLine)
	}
	if mode != "preflight" && (checked.Sub(quietSince) < liveQuiet || !last.IsZero() && checked.Sub(last) < liveQuiet) {
		t.Fatalf("not started: the login has not been quiet for %s", liveQuiet)
	}

	var proxyLog testlog.Buffer
	observer := &liveLoginObserver{base: &oauth2.Transport{Source: creds.TokenSource}}
	endpoint := ompsessions.Endpoint{SocketDir: testtmp.Dir(t, ompsessions.SocketName), User: login, Database: database}
	called := time.Now()
	proxy, err := Start(ctx, Config{
		Socket: endpoint.Socket(), Instance: instance, User: login, Database: database,
		ImpersonateServiceAccount: account, ProofTimeout: 30 * time.Second, Drain: time.Second,
		Log: io.MultiWriter(os.Stdout, &proxyLog), disableRounds: mode != "rounds",
		google: googleEndpoints{iam: observer},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, ok := observer.first()
	if !ok {
		_ = proxy.Close()
		t.Fatal("the proxy started with no login token from IAM Credentials")
	}
	run := liveRun{mode: mode, login: login, schedule: schedule, start: first.issued}
	fmt.Printf("start=%s start_called=%s first_token_expiry=%s mode=%s instance=%s account=%s login=%s database=%s clients=%d end_minute=%d\n",
		run.start.UTC().Format(time.RFC3339Nano), called.UTC().Format(time.RFC3339Nano), first.expiry.UTC().Format(time.RFC3339Nano),
		mode, instance, account, login, database, schedule.clients, int(schedule.end/time.Minute))

	cfg, err := pgx.ParseConfig(endpoint.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Fallbacks = nil
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conns := make([]*pgx.Conn, schedule.clients)
	var closeOnce sync.Once
	closeAll := func() {
		closeOnce.Do(func() {
			closed := 0
			for _, conn := range conns {
				if conn != nil {
					done, stop := context.WithTimeout(context.Background(), 5*time.Second)
					_ = conn.Close(done)
					stop()
					closed++
				}
			}
			err := proxy.Close()
			fmt.Printf("%s closed clients=%d proxy_close_error=%v\n", time.Now().UTC().Format(time.RFC3339Nano), closed, err)
		})
	}
	defer closeAll()

	for i := range schedule.clients {
		if err := liveWaitUntil(ctx, run.at(schedule.setupStart+time.Duration(i)*schedule.setupSpan/time.Duration(schedule.clients))); err != nil {
			t.Fatalf("setup: %v", err)
		}
		opening := time.Now()
		if i == 0 {
			run.setupStart = opening
		}
		connect, endConnect := context.WithTimeout(ctx, 30*time.Second)
		conn, err := pgx.ConnectConfig(connect, cfg)
		endConnect()
		client := liveClient{opening: opening}
		if err != nil {
			client.samples = []liveSample{liveFailed(opening, err)}
			fmt.Printf("%s client=%d opening=%s error=%q sqlstate=%s\n", liveStamp(client.samples[0].ended), i, liveStamp(opening), err.Error(), client.samples[0].state)
		} else {
			conns[i], client.opened = conn, time.Now()
			client.samples = []liveSample{liveSampleOf(ctx, conn)}
			fmt.Printf("%s client=%d opening=%s opened=%s %s\n", liveStamp(client.samples[0].ended), i, liveStamp(opening), liveStamp(client.opened), liveAnswer("first", client.samples[0]))
		}
		run.clients = append(run.clients, client)
	}
	run.setupEnd = time.Now()
	fmt.Printf("setup_start=%s setup_end=%s\n", liveStamp(run.setupStart), liveStamp(run.setupEnd))

	for offset := schedule.setupCheck; offset <= schedule.end; offset += time.Minute {
		if err := liveWaitUntil(ctx, run.at(offset)); err != nil {
			t.Fatalf("minute %d: %v", int(offset/time.Minute), err)
		}
		// The setup check comes first in its minute, so its reads have the minute whatever the
		// minute's transactions take, and a stop comes before any of them.
		if offset == schedule.setupCheck {
			missing, reason := logs.checkSetup(ctx, &run, run.at(schedule.setupCheck+50*time.Second))
			for i, c := range run.clients {
				if c.samples[0].err != "" {
					fmt.Printf("setup_client_error client=%d error=%q\n", i, c.samples[0].err)
				} else if !c.opened.IsZero() {
					born, ok := run.birthOf(c.samples[0].pid, run.setupEnd)
					fmt.Printf("setup_backend client=%d pid=%d record=%s phase=%s\n", i, c.samples[0].pid, liveStamp(born), run.phase(born, ok))
				}
			}
			fmt.Printf("setup_check missing_pids=%v reason=%q\n", missing, reason)
			if len(missing) > 0 {
				run.setupCheck = fmt.Sprintf("backends %v: %s", missing, reason)
			}
			// A stop in setup is a failed precondition and comes before any outcome, a setup
			// client's error included.
			if run.setupCheck != "" && mode != "preflight" {
				closeAll()
				fmt.Println("outcome=setup-stop")
				t.Fatalf("setup stop: %s", run.setupCheck)
			}
		}
		label := fmt.Sprintf("minute=%d", int(offset/time.Minute))
		for i, conn := range conns {
			// A client that never signed in is not opened again; one whose connection closed
			// keeps being asked on it, with no reconnection.
			if conn == nil {
				continue
			}
			sample := liveSampleOf(ctx, conn)
			run.clients[i].samples = append(run.clients[i].samples, sample)
			fmt.Printf("%s client=%d %s\n", liveStamp(sample.ended), i, liveAnswer(label, sample))
		}
	}
	ended := time.Now()
	closeAll()
	fmt.Printf("run_end=%s\n", liveStamp(ended))

	births, refusals := logs.finalRead(ctx, t, run, called, ended)
	run.births, run.refusals = births, refusals
	run.roundLines = signInRoundLines(proxyLog.String())
	for _, line := range run.backendLines() {
		fmt.Println(line)
	}
	fmt.Printf("max_birth_after_sample_end=%s allowed=%s\n", run.maxBirthLag(), liveSkew)
	for _, line := range run.reportLines() {
		fmt.Println(line)
	}
	failures := run.verdict()
	for i, failure := range failures {
		if i == 50 {
			fmt.Printf("failure: and %d more\n", len(failures)-i)
			break
		}
		fmt.Printf("failure: %s\n", failure)
	}
	if len(failures) > 0 {
		fmt.Println("outcome=fail")
		t.Fatalf("%d failed conditions", len(failures))
	}
	fmt.Printf("outcome=pass mode=%s; the independent instance-log read is still required\n", mode)
}

func liveStamp(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func liveAnswer(label string, s liveSample) string {
	if s.err != "" {
		return fmt.Sprintf("%s began=%s error=%q sqlstate=%s", label, liveStamp(s.began), s.err, s.state)
	}
	return fmt.Sprintf("%s began=%s current_user=%q pg_backend_pid=%d", label, liveStamp(s.began), s.user, s.pid)
}

func liveWaitUntil(ctx context.Context, at time.Time) error {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func liveFailed(began time.Time, err error) liveSample {
	s := liveSample{began: began, ended: time.Now(), err: err.Error()}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		s.state = pgErr.Code
	}
	return s
}

func liveSampleOf(ctx context.Context, conn *pgx.Conn) liveSample {
	began := time.Now()
	query, endQuery := context.WithTimeout(ctx, 30*time.Second)
	user, pid, err := liveMinute(query, conn)
	endQuery()
	if err != nil {
		return liveFailed(began, err)
	}
	return liveSample{began: began, ended: time.Now(), user: user, pid: pid}
}

func liveMinute(ctx context.Context, conn *pgx.Conn) (user string, pid int32, err error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		"SET LOCAL search_path = pg_catalog, pg_temp",
		"SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'",
		"SET LOCAL row_security = off",
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return "", 0, err
		}
	}
	if err := tx.QueryRow(ctx, "SELECT current_user, pg_backend_pid()").Scan(&user, &pid); err != nil {
		return "", 0, err
	}
	return user, pid, tx.Commit(ctx)
}

func signInRoundLines(log string) []string {
	var lines []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.HasPrefix(line, "sessionproxy: sign-in round ") {
			lines = append(lines, line)
		}
	}
	return lines
}

type liveLoginToken struct{ issued, expiry time.Time }

// liveLoginObserver carries the proxy's IAM Credentials calls with the pod's own credentials, as
// the impersonation library's own client does, and prints when each login token was issued and
// when it expires as it arrives. It never keeps or prints a token.
type liveLoginObserver struct {
	base   http.RoundTripper
	mu     sync.Mutex
	tokens []liveLoginToken
}

func (o *liveLoginObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	login := false
	if req.Body != nil && strings.HasSuffix(req.URL.Path, ":generateAccessToken") {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		var ask struct {
			Scope []string `json:"scope"`
		}
		login = json.Unmarshal(body, &ask) == nil && slices.Contains(ask.Scope, sqlLoginScope)
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	resp, err := o.base.RoundTrip(req)
	if err != nil || !login || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return resp, err
	}
	var answer struct {
		ExpireTime time.Time `json:"expireTime"`
	}
	if json.Unmarshal(body, &answer) == nil && !answer.ExpireTime.IsZero() {
		issued := time.Now()
		o.mu.Lock()
		o.tokens = append(o.tokens, liveLoginToken{issued: issued, expiry: answer.ExpireTime})
		o.mu.Unlock()
		fmt.Printf("login_token issued=%s expiry=%s\n", liveStamp(issued), liveStamp(answer.ExpireTime))
	}
	return resp, nil
}

func (o *liveLoginObserver) first() (liveLoginToken, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.tokens) == 0 {
		return liveLoginToken{}, false
	}
	return o.tokens[0], true
}

func livePoolerCount(ctx context.Context, client *http.Client, project, name string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://sqladmin.googleapis.com/v1/projects/"+project+"/instances/"+name, nil)
	if err != nil {
		return 0, err
	}
	var instance struct {
		Settings struct {
			ConnectionPoolConfig struct {
				PoolerCount int `json:"poolerCount"`
			} `json:"connectionPoolConfig"`
		} `json:"settings"`
	}
	if err := liveJSON(client, req, &instance); err != nil {
		return 0, err
	}
	return instance.Settings.ConnectionPoolConfig.PoolerCount, nil
}

func liveJSON(client *http.Client, req *http.Request, into any) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: HTTP %d: %.300s", req.Method, req.URL.Path, resp.StatusCode, body)
	}
	return json.Unmarshal(body, into)
}

// liveLogReader reads the instance's PostgreSQL log in Cloud Logging, as the pod.
type liveLogReader struct {
	client                               *http.Client
	project, databaseID, login, database string
}

// liveIngestion is how far each read reaches past its interval: Cloud Logging's entry timestamp
// can come after a line's own time, and liveEvidence keeps only lines whose own time is inside.
const liveIngestion = time.Minute

func (l liveLogReader) filter(from, to time.Time, extra string) string {
	return fmt.Sprintf(`resource.type="cloudsql_database" AND resource.labels.database_id=%q AND timestamp>=%q AND timestamp<=%q AND textPayload:%q%s`,
		l.databaseID, from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), l.login, extra)
}

// list reads every page of a filter.
func (l liveLogReader) list(ctx context.Context, filter, order string) ([]liveLogEntry, error) {
	var entries []liveLogEntry
	token := ""
	for {
		body, err := json.Marshal(map[string]any{
			"resourceNames": []string{"projects/" + l.project}, "filter": filter, "orderBy": order, "pageSize": 1000, "pageToken": token,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://logging.googleapis.com/v2/entries:list", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		var page struct {
			Entries       []liveLogEntry `json:"entries"`
			NextPageToken string         `json:"nextPageToken"`
		}
		if err := liveJSON(l.client, req, &page); err != nil {
			return nil, err
		}
		entries = append(entries, page.Entries...)
		if page.NextPageToken == "" {
			return entries, nil
		}
		token = page.NextPageToken
	}
}

// lastSignIn is the login's latest connection authorized record, on any database, in the 24 hours
// before now, and its line; zero and "" for none.
func (l liveLogReader) lastSignIn(ctx context.Context, now time.Time) (time.Time, string, error) {
	entries, err := l.list(ctx, l.filter(now.Add(-24*time.Hour), now, ` AND textPayload:"connection authorized"`), "timestamp desc")
	if err != nil {
		return time.Time{}, "", err
	}
	births, _, err := liveEvidence(entries, l.login, "", now.Add(-24*time.Hour), now)
	if err != nil {
		return time.Time{}, "", err
	}
	var last time.Time
	for _, at := range births {
		if latest := at[len(at)-1]; latest.After(last) {
			last = latest
		}
	}
	if last.IsZero() {
		return last, "", nil
	}
	stamp := last.Format("2006-01-02 15:04:05.000 MST")
	for _, entry := range entries {
		if strings.HasPrefix(entry.TextPayload, stamp) && strings.Contains(entry.TextPayload, "connection authorized") {
			return last, entry.TextPayload, nil
		}
	}
	return last, "", nil
}

// checkSetup reads setup's records until every setup backend has one or until is reached, and
// names the backends still without one, with why. A log that cannot be read by then, or a line of
// it this cannot read, shows no setup backend's record, so it names them all. Setup reaches
// liveSkew past each end, as the instance's clock is not the pod's.
func (l liveLogReader) checkSetup(ctx context.Context, run *liveRun, until time.Time) ([]int32, string) {
	var failure error
	for {
		read, stop := context.WithDeadline(ctx, until)
		entries, err := l.list(read, l.filter(run.setupStart.Add(-liveSkew), run.setupEnd.Add(liveIngestion), ""), "timestamp asc")
		stop()
		if err == nil {
			births, _, err := liveEvidence(entries, l.login, l.database, run.setupStart.Add(-liveSkew), run.setupEnd.Add(liveSkew))
			if err != nil {
				failure = err
				break
			}
			run.births, failure = births, nil
			if len(run.setupMissing()) == 0 {
				return nil, ""
			}
		} else {
			failure = err
			fmt.Printf("setup_check read_error=%q\n", err.Error())
		}
		if time.Now().Add(10*time.Second).After(until) || liveWaitUntil(ctx, time.Now().Add(10*time.Second)) != nil {
			break
		}
	}
	if failure != nil {
		run.births = nil
		return run.setupMissing(), "log-unreadable: " + failure.Error()
	}
	return run.setupMissing(), "no connection authorized record inside setup"
}

// finalRead reads the run's whole interval once ingestion has caught up with every backend that
// served a sample, or after its last attempt, and prints each record it counts.
func (l liveLogReader) finalRead(ctx context.Context, t *testing.T, run liveRun, from, to time.Time) (map[int32][]time.Time, []time.Time) {
	filter := l.filter(from, to.Add(liveIngestion), "")
	fmt.Printf("log_filter=%s\n", filter)
	unreadable := func(err error) {
		fmt.Println("outcome=log-unreadable")
		t.Fatalf("the instance's log could not be read after the run's end: %v", err)
	}
	if err := liveWaitUntil(ctx, time.Now().Add(2*time.Minute)); err != nil {
		unreadable(err)
	}
	for attempt := 1; ; attempt++ {
		entries, err := l.list(ctx, filter, "timestamp asc")
		if err == nil {
			births, refusals, err := liveEvidence(entries, l.login, l.database, from, to)
			if err != nil {
				unreadable(err)
			}
			unrecorded := run.unrecorded(births)
			if len(unrecorded) == 0 || attempt == 6 {
				fmt.Printf("log_read attempt=%d entries=%d refusals=%d unrecorded_backends=%v\n", attempt, len(entries), len(refusals), unrecorded)
				for _, entry := range entries {
					if strings.Contains(entry.TextPayload, "Credentials authentication failed") || strings.Contains(entry.TextPayload, "connection authorized") {
						fmt.Printf("log %s %s\n", liveStamp(entry.Timestamp), entry.TextPayload)
					}
				}
				return births, refusals
			}
			fmt.Printf("log_read attempt=%d unrecorded_backends=%v\n", attempt, unrecorded)
		} else if attempt == 6 {
			unreadable(err)
		} else {
			fmt.Printf("log_read attempt=%d error=%q\n", attempt, err.Error())
		}
		if err := liveWaitUntil(ctx, time.Now().Add(time.Minute)); err != nil {
			unreadable(err)
		}
	}
}
