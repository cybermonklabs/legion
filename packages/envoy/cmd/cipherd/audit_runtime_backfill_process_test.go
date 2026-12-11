//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
)

// These are the real command's safe public JSON fields. The driver never decodes facts from its stdout.
type bfrReceipt struct {
	Complete         bool      `json:"complete"`
	Inserted         int64     `json:"inserted"`
	Remaining        *int64    `json:"remaining,omitempty"`
	CheckedAt        time.Time `json:"checked_at"`
	SourceGeneration string    `json:"source_generation,omitempty"`
	SchemaDigest     string    `json:"schema_digest,omitempty"`
	SessionUser      string    `json:"session_user,omitempty"`
	CurrentUser      string    `json:"current_user,omitempty"`
}

type bfrResult struct {
	code           int
	stdout, stderr string
	start, end     time.Time
	receipt        bfrReceipt
	valid          bool
}

func (p bfrResult) complete(inserted int64) bool {
	return p.valid && p.code == 0 && p.stderr == "" && p.receipt.Complete && p.receipt.Remaining != nil && *p.receipt.Remaining == 0 && (inserted < 0 || p.receipt.Inserted == inserted)
}

type bfrProcess struct {
	cmd        *exec.Cmd
	out, err   bytes.Buffer
	done       chan struct{}
	start, end time.Time
}

func bfrStart(t *testing.T, binary, dsn string, args, env []string) *bfrProcess {
	t.Helper()
	cmd := migrationCommand(t, binary, dsn, args...)
	cmd.Env = append(cmd.Env, "TMPDIR="+os.Getenv("TMPDIR"))
	cmd.Env = append(cmd.Env, env...)
	p := &bfrProcess{cmd: cmd, done: make(chan struct{}), start: time.Now()}
	cmd.Stdout, cmd.Stderr = &p.out, &p.err
	if cmd.Start() != nil {
		t.Fatal("start the supplied actual database-only command")
	}
	go func() { _ = cmd.Wait(); p.end = time.Now(); close(p.done) }()
	// Kill and wait before the scenario database's cleanup. No second Wait and no leaked copier goroutine.
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

func (p *bfrProcess) result(t *testing.T) bfrResult {
	t.Helper()
	testwait.Receive(t, "the actual database-only command to exit", p.done)
	r := bfrResult{code: p.cmd.ProcessState.ExitCode(), stdout: p.out.String(), stderr: p.err.String(), start: p.start, end: p.end}
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	dec.DisallowUnknownFields()
	r.valid = strings.Count(r.stdout, "\n") == 1 && dec.Decode(&r.receipt) == nil && dec.Decode(new(any)) == io.EOF && !r.receipt.CheckedAt.IsZero() && r.receipt.CheckedAt.Location() == time.UTC
	return r
}

func bfrRunCommand(t *testing.T, binary, dsn string, args []string) bfrResult {
	return bfrStart(t, binary, dsn, args, nil).result(t)
}

// start starts the tested broker's real `audit-facts backfill` on dsn, with env added.
func (b bfrScenario) start(t *testing.T, dsn string, env ...string) *bfrProcess {
	t.Helper()
	return bfrStart(t, b.in.broker, dsn, []string{"audit-facts", "backfill"}, env)
}

func (b bfrScenario) command(t *testing.T, r *writerRig, label string, env []string) bfrResult {
	return b.commandDSN(t, r, label, storetest.MigrationURL(t, r.dbURL), env)
}

func (b bfrScenario) commandDSN(t *testing.T, r *writerRig, label, dsn string, env []string) bfrResult {
	t.Helper()
	before := bfrOriginal(t, r.db)
	migrations := bfrDigestQuery(t, r.db, `select to_jsonb(m)::text from broker_schema_migrations m order by version`)
	p := b.start(t, dsn, env...).result(t)
	b.recordRun(label, p)
	b.judge("backfill-original-bytes", label, before == bfrOriginal(t, r.db), "every original audit/authority byte remains unchanged across the real command", map[string]any{"original_bytes_equal": before == bfrOriginal(t, r.db)})
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse supplied migration login")
	}
	login := config.ConnConfig.User
	digest, err := store.MigrationsDigest()
	if err != nil {
		t.Fatal("read embedded migration identity")
	}
	b.judge("backfill-database-only", label, p.valid && p.receipt.SchemaDigest == digest && p.receipt.SessionUser == login && p.receipt.CurrentUser == "cipher_migrate" && migrations == bfrDigestQuery(t, r.db, `select to_jsonb(m)::text from broker_schema_migrations m order by version`) && !strings.Contains(p.stdout+p.stderr, "broker listening"), "database-only configuration authenticates the migration LOGIN and selects cipher_migrate without applying migrations or starting a server", map[string]any{"valid_receipt": p.valid, "session_user": p.receipt.SessionUser, "current_user": p.receipt.CurrentUser, "login_equal": p.receipt.SessionUser == login, "migration_role_selected": p.receipt.CurrentUser == "cipher_migrate", "migration_set_unchanged": migrations == bfrDigestQuery(t, r.db, `select to_jsonb(m)::text from broker_schema_migrations m order by version`), "schema_digest_equal": p.receipt.SchemaDigest == digest})
	return p
}

func (b bfrScenario) recordRun(label string, p bfrResult) {
	// SQLSTATE and booleans only: never save a URL, arbitrary trigger message, stdout body, caller text or facts.
	state := ""
	if start := strings.Index(p.stderr, "SQLSTATE "); start >= 0 && len(p.stderr) >= start+14 {
		state = p.stderr[start+9 : start+14]
	}
	b.e.record("", "command-"+label, auditPass, "actual process start through final receipt or failure", map[string]any{"exit": p.code, "receipt_valid": p.valid, "complete": p.receipt.Complete, "inserted": p.receipt.Inserted, "remaining": p.receipt.Remaining, "checked_at": p.receipt.CheckedAt, "source_generation": p.receipt.SourceGeneration, "schema_digest": p.receipt.SchemaDigest, "session_user": p.receipt.SessionUser, "current_user": p.receipt.CurrentUser, "sqlstate": state, "elapsed_ns": p.end.Sub(p.start).Nanoseconds()})
}

func bfrRelay(t *testing.T, dsn string) (*pgrelay.Relay, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("parse fixture database location")
	}
	relay := pgrelay.Start(t, u.Host)
	proxied, err := relay.URL(dsn)
	if err != nil {
		t.Fatal("route the actual command through the PostgreSQL observer")
	}
	return relay, proxied
}

func bfrExec(t *testing.T, db *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal("scenario SQL failed (fixture text withheld)")
	}
}

func bfrMissing(r *writerRig) int64 {
	var n int64
	if r.db.QueryRow(context.Background(), `select count(*) from audit a where facts is null and not exists(select from audit_facts_backfill b where b.source_generation=a.source_generation and b.audit_id=a.id)`).Scan(&n) != nil {
		r.t.Fatal("read independent all-generation missing-facts count")
	}
	return n
}

func bfrIDs(r *writerRig, where string) []int64 {
	rows, err := r.db.Query(context.Background(), `select id from audit where `+where+` order by id`)
	if err != nil {
		r.t.Fatal("read fixture row identities")
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) != nil {
			r.t.Fatal("read fixture identity")
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil {
		r.t.Fatal("read fixture identities")
	}
	return ids
}

func bfrFilledIDs(r *writerRig, ids []int64) int {
	var n int
	if r.db.QueryRow(context.Background(), `select count(*) from audit_facts_backfill where audit_id=any($1::bigint[])`, ids).Scan(&n) != nil {
		r.t.Fatal("count rollout facts")
	}
	return n
}

func bfrDigestQuery(t *testing.T, db *pgx.Conn, query string) string {
	t.Helper()
	h := sha256.New()
	rows, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatal("open private immutable-byte observation")
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			t.Fatal("read private immutable-byte observation")
		}
		bfrDigestWrite(h, raw)
	}
	if rows.Err() != nil {
		t.Fatal("read complete immutable-byte observation")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// bfrDigestWrite adds one observed row's text to a digest, length-prefixed so rows cannot run
// together.
func bfrDigestWrite(h io.Writer, raw string) {
	_, _ = io.WriteString(h, strconv.Itoa(len(raw))+":"+raw)
}

func bfrOriginal(t *testing.T, db *pgx.Conn) string {
	// Mutable domain values are deliberately excluded. Everything signed, canonical and original audit is included.
	return bfrDigestQuery(t, db, `select to_jsonb(a)::text from audit a order by id,at`) +
		bfrDigestQuery(t, db, `select jsonb_build_array(id,reason,record_id)::text from requests order by id`) +
		bfrDigestQuery(t, db, `select to_jsonb(c)::text from credential_requests c order by id`) +
		bfrDigestQuery(t, db, `select to_jsonb(e)::text from credential_request_events e order by id`)
}

type bfrWinner struct {
	Facts      string
	At, Frozen time.Time
}

func bfrWinners(t *testing.T, db *pgx.Conn) map[string]bfrWinner {
	t.Helper()
	rows, err := db.Query(context.Background(), `select source_generation::text||'/'||audit_id::text,facts::text,at,frozen_at from audit_facts_backfill order by source_generation,audit_id`)
	if err != nil {
		t.Fatal("read private first-winner bytes")
	}
	defer rows.Close()
	result := map[string]bfrWinner{}
	for rows.Next() {
		var k string
		var v bfrWinner
		if rows.Scan(&k, &v.Facts, &v.At, &v.Frozen) != nil {
			t.Fatal("read first-winner bytes")
		}
		result[k] = v
	}
	if rows.Err() != nil {
		t.Fatal("read all first-winner bytes")
	}
	return result
}
func bfrKeeps(before, after map[string]bfrWinner) bool {
	for k, v := range before {
		if !reflect.DeepEqual(v, after[k]) {
			return false
		}
	}
	return true
}

func bfrExpected(t *testing.T, db *pgx.Conn) {
	t.Helper()
	bfrExec(t, db, `create schema if not exists backfill_test;drop table if exists backfill_test.bfr_expected;create table backfill_test.bfr_expected(enrollment_id text not null,request_id text not null,facts jsonb not null,primary key(enrollment_id,request_id))`)
	// One independent preceding-join observation per distinct source pair, before any domain mutation.
	query := `with keys as materialized (select distinct on(coalesce(enrollment_id::text,''),coalesce(request_id::text,'')) id,coalesce(enrollment_id::text,'') enrollment,coalesce(request_id::text,'') request from audit order by coalesce(enrollment_id::text,''),coalesce(request_id::text,''),id)
		select x.enrollment,x.request,(` + fieldsFactsJoin + `x.id) from keys x`
	rows, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatal("observe the independent migration-time join")
	}
	var values [][]any
	for rows.Next() {
		var enrollment, request string
		var raw []byte
		if rows.Scan(&enrollment, &request, &raw) != nil {
			t.Fatal("read migration-time oracle")
		}
		var facts audit.Facts
		if json.Unmarshal(raw, &facts) != nil {
			t.Fatal("decode the migration-time oracle")
		}
		facts = (audit.Redactor{}).Facts(facts)
		values = append(values, []any{enrollment, request, string(fieldsJSON(facts))})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal("read all migration-time oracle pairs")
	}
	if _, err := db.CopyFrom(context.Background(), pgx.Identifier{"backfill_test", "bfr_expected"}, []string{"enrollment_id", "request_id", "facts"}, pgx.CopyFromRows(values)); err != nil {
		t.Fatal("retain the private expected-facts observation")
	}
}

func bfrCompare(t *testing.T, db *pgx.Conn, known []string) (mismatches int, count int64, matches int) {
	t.Helper()
	if db.QueryRow(context.Background(), `select count(*),count(*) filter(where b.facts<>e.facts or b.at<>a.at or e.facts is null) from audit_facts_backfill b join audit a on a.source_generation=b.source_generation and a.id=b.audit_id left join backfill_test.bfr_expected e on e.enrollment_id=coalesce(a.enrollment_id::text,'') and e.request_id=coalesce(a.request_id::text,'')`).Scan(&count, &mismatches) != nil {
		t.Fatal("compare every frozen projection with its migration-time oracle")
	}
	// One scan: each side row's text is checked against every token, and each (row, token) match
	// counts once, as one count per token would sum them.
	if db.QueryRow(context.Background(), `select count(*) from (select facts::text f from audit_facts_backfill) b cross join lateral unnest($1::text[]) k where position(k in b.f)>0`, known).Scan(&matches) != nil {
		t.Fatal("check private caller-text sentinel matches")
	}
	return
}

func bfrBatchDimensions(t *testing.T, db *pgx.Conn) map[string]any {
	t.Helper()
	rows, err := db.Query(context.Background(), `select b.frozen_at,count(*),sum(octet_length(b.facts::text)),max(octet_length(b.facts::text)),count(distinct (a.enrollment_id,a.request_id)) from audit_facts_backfill b join audit a on a.source_generation=b.source_generation and a.id=b.audit_id group by b.frozen_at order by b.frozen_at`)
	if err != nil {
		t.Fatal("read actual committed batch dimensions")
	}
	defer rows.Close()
	var counts, pairs []int64
	var largest, bytesTotal int64
	var starts []time.Time
	for rows.Next() {
		var at time.Time
		var n, size, wide, keys int64
		if rows.Scan(&at, &n, &size, &wide, &keys) != nil {
			t.Fatal("read actual committed batch")
		}
		counts = append(counts, n)
		pairs = append(pairs, keys)
		starts = append(starts, at)
		bytesTotal += size
		largest = max(largest, wide)
	}
	if rows.Err() != nil {
		t.Fatal("read all committed batch dimensions")
	}
	maxRows, maxPairs := int64(0), int64(0)
	for i, n := range counts {
		maxRows = max(maxRows, n)
		maxPairs = max(maxPairs, pairs[i])
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i] < pairs[j] })
	median := int64(0)
	if len(pairs) > 0 {
		median = pairs[len(pairs)/2]
	}
	// The candidate cap and the facts budget are the command's configured bounds, not measurements.
	return map[string]any{"committed_batches": len(counts), "max_rows": maxRows, "max_distinct_pairs": maxPairs, "median_distinct_pairs": median, "facts_text_bytes": bytesTotal, "largest_complete_row_bytes": largest, "configured_max_candidates": 1000, "configured_facts_json_budget_bytes": 8 << 20, "one_crossing_complete_row_allowed": true, "batch_start_times": starts}
}

// bfrPG runs tool, a PostgreSQL client, with args against the database dsn names, and answers its
// exit status, -1 when it did not run, and its output. Every file args names lies in dir, which
// tool reads, and writes too when writable; "" is none. The connection is tool's PG*
// environment: no password or URL is an argument.
//
// With AUDIT_PG_SERVICE_CONTAINER set, tool is the server's own release: it runs in a container
// of that service container's image, on the host network so the URL's address reaches the server
// as it does from here, as this process's user, with dir bound at its own path, and its output is
// its log, standard error included. Otherwise tool is the one on PATH, and its output is its
// standard output.
func bfrPG(t *testing.T, dsn, dir string, writable bool, tool string, args ...string) (int, string) {
	t.Helper()
	u, err := url.Parse(libpqURL(t, dsn))
	if err != nil {
		t.Fatal("parse isolated database identity")
	}
	password, _ := u.User.Password()
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "5432"
	}
	env := map[string]string{"PGHOST": host, "PGPORT": port, "PGUSER": u.User.Username(), "PGDATABASE": strings.TrimPrefix(u.Path, "/"), "PGPASSWORD": password, "PGSSLMODE": "disable", "PGOPTIONS": u.Query().Get("options")}
	ctx := testwait.Context(t)
	if os.Getenv("AUDIT_PG_SERVICE_CONTAINER") == "" {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal("the logical-copy proof requires PG18 pg_dump/pg_restore and psql, or AUDIT_PG_SERVICE_CONTAINER")
		}
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		_ = cmd.Run()
		if cmd.ProcessState == nil {
			return -1, ""
		}
		return cmd.ProcessState.ExitCode(), out.String()
	}
	service, err := auditPGService()
	if err != nil {
		t.Fatal("read the PostgreSQL service container: ", err)
	}
	info, err := service.Inspect(ctx)
	if err != nil {
		t.Fatal("inspect the PostgreSQL service container: ", err)
	}
	var mounts []mount.Mount
	if dir != "" {
		if !filepath.IsAbs(dir) {
			t.Fatal("a PostgreSQL client's directory must be absolute")
		}
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: dir, Target: dir, ReadOnly: !writable})
	}
	user := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          info.Image,
			Entrypoint:     []string{tool},
			Cmd:            args,
			Env:            env,
			ConfigModifier: func(config *container.Config) { config.User = user },
			HostConfigModifier: func(host *container.HostConfig) {
				host.NetworkMode = "host"
				host.Mounts = mounts
			},
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start %s in a container of the PostgreSQL service's image: %v", tool, err)
	}
	var exited *container.State
	testwait.Until(t, tool+" in its container to exit", func() (string, bool) {
		state, err := c.State(ctx)
		if err != nil {
			return err.Error(), true
		}
		exited = state
		return state.Status, !state.Running
	})
	out, _ := containerLog(ctx, c)
	if exited == nil {
		return -1, out
	}
	return exited.ExitCode, out
}

func bfrRestricted(t *testing.T, r *writerRig) (role, passfile, dsn string) {
	t.Helper()
	adminURL := storetest.AdminURL(t, r.dbURL)
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		t.Fatal("make fixture password")
	}
	password := hex.EncodeToString(random)
	role = "bfr_login_" + hex.EncodeToString(random[:6])
	ident := pgx.Identifier{role}.Sanitize()
	bfrExec(t, r.db, "create role "+ident+" login password '"+password+"'")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		db, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Error("connect to remove scenario login")
			return
		}
		defer db.Close(ctx)
		for _, sql := range []string{"drop owned by " + ident, "drop role " + ident} {
			if _, err := db.Exec(ctx, sql); err != nil {
				t.Error("remove scenario-owned restricted login")
			}
		}
	})
	var schema string
	if r.db.QueryRow(context.Background(), `select current_schema()`).Scan(&schema) != nil {
		t.Fatal("read fixture schema")
	}
	bfrExec(t, r.db, "grant connect on database "+pgx.Identifier{r.db.Config().Database}.Sanitize()+" to "+ident)
	// The restricted fixture login's rights are audit_facts_test.go's, the serving inventory plus
	// the schema-version read the backfill's schema check takes.
	for _, grant := range backfillFixtureRights {
		bfrExec(t, r.db, fmt.Sprintf(grant, pgx.Identifier{schema}.Sanitize(), ident))
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("parse fixture login URL")
	}
	u.User = url.User(role)
	q := u.Query()
	q.Del("user")
	q.Del("password")
	u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	passfile = writeTempFile(t, "backfill-pgpass", []byte("*:*:*:"+role+":"+password+"\n"))
	if os.Chmod(passfile, 0600) != nil {
		t.Fatal("protect fixture passfile")
	}
	return role, passfile, u.String()
}

func bfrNoListener(t *testing.T, pid int) bool {
	t.Helper()
	fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal("read owned command descriptors")
	}
	sockets := map[string]bool{}
	for _, fd := range fds {
		link, _ := os.Readlink(filepath.Join(fmt.Sprintf("/proc/%d/fd", pid), fd.Name()))
		if strings.HasPrefix(link, "socket:[") {
			sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	for _, name := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, name))
		if err != nil {
			t.Fatal("read owned command network observation")
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) > 9 && f[3] == "0A" && sockets[f[9]] {
				return false
			}
		}
	}
	return true
}
