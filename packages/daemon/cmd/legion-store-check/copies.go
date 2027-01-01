package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type copies struct {
	admin    *pgx.ConnConfig
	worker   *pgx.ConnConfig
	server   pinned
	tls      string
	prefix   string
	made     map[string]bool
	workerIs bool
	report   *report
}

const (
	reference   = "reference"
	definitions = "definitions"
)

var freshDatabases = []string{"postgres", "template0", "template1"}

var tlsModes = []string{"disable", "prefer", "require", "verify-full"}

func scratchConfig(dsn string) (config *pgx.ConnConfig, tls string, err error) {
	const names = "SCRATCH_DSN is no postgres:// URL that names one host and its port"
	plain := !strings.ContainsFunc(dsn, func(r rune) bool { return r <= ' ' || r > '~' })
	address, err := url.Parse(dsn)
	if err != nil || !plain || !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") ||
		address.Hostname() == "" || address.Port() == "" || strings.Contains(address.Host, ",") {
		return nil, "", unknown(names)
	}
	for name := range address.Query() {
		if name != "sslmode" && name != "connect_timeout" {
			return nil, "", unknown("SCRATCH_DSN sets a parameter other than sslmode and connect_timeout")
		}
	}
	tls = cmp.Or(address.Query().Get("sslmode"), "prefer")
	if !slices.Contains(tlsModes, tls) {
		return nil, "", unknown("SCRATCH_DSN sets another sslmode than disable, prefer, require or verify-full")
	}
	config, err = pgx.ParseConfig(dsn)
	if err != nil {
		return nil, "", unknown("SCRATCH_DSN is no PostgreSQL connection string")
	}
	elsewhere := func(host string, port uint16) bool {
		return host != address.Hostname() || strconv.Itoa(int(port)) != address.Port()
	}
	if elsewhere(config.Host, config.Port) || slices.ContainsFunc(config.Fallbacks, func(f *pgconn.FallbackConfig) bool { return elsewhere(f.Host, f.Port) }) {
		return nil, "", unknown(names)
	}
	return config, tls, nil
}

var quietServer = map[string]string{
	"log_min_messages": "panic", "log_min_error_statement": "panic", "log_statement": "none", "log_duration": "off",
	"log_min_duration_statement": "-1", "log_min_duration_sample": "-1", "log_parameter_max_length": "0", "log_parameter_max_length_on_error": "0",
}

func openCopies(ctx context.Context, dsn string, r *report) (*copies, error) {
	config, tls, err := scratchConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams = map[string]string{"timezone": "UTC", "application_name": "legion-store-check"}
	var mark [6]byte
	var password [24]byte
	for _, random := range [][]byte{mark[:], password[:]} {
		if _, err := rand.Read(random); err != nil {
			return nil, unknown("no random name for the copies")
		}
	}
	c := &copies{admin: config, worker: config.Copy(), tls: tls, prefix: "legion_store_check_" + hex.EncodeToString(mark[:]) + "_", made: map[string]bool{}, report: r}
	c.worker.User, c.worker.Password = c.prefix+"worker", hex.EncodeToString(password[:])
	conn, err := c.administer(ctx)
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == insufficientPrivilege {
		return nil, unknown(noSuperuser)
	}
	if err != nil {
		return nil, unknown("the scratch server does not answer: %s", r.names.cause(err))
	}
	defer hangUp(ctx, conn)
	var address, instance string
	if address, _, err = net.SplitHostPort(conn.PgConn().Conn().RemoteAddr().String()); err != nil {
		return nil, unknown("the scratch server has no address that the check can keep to")
	}
	var others int
	var superuser bool
	if err := conn.QueryRow(ctx, `select (select count(*) from pg_database where datname <> all($1::text[])), rolsuper from pg_roles where rolname = current_user`,
		freshDatabases).Scan(&others, &superuser); err != nil {
		return nil, unknown("the scratch server does not list its databases: %s", r.names.cause(err))
	}
	if err := conn.QueryRow(ctx, readInstance).Scan(&instance); err != nil {
		return nil, unknown("the scratch server does not say which server it is: %s", r.names.cause(err))
	}
	c.server = pinned{address, instance}
	if others > 0 {
		return nil, unknown("the scratch server holds %d database(s) that a fresh server has not, so the check does not start on it", others)
	}
	if !superuser {
		return nil, unknown(noSuperuser)
	}
	if err := c.hire(ctx, conn); err != nil {
		return nil, unknown("the scratch server makes no user for the dump: %s", r.names.cause(err))
	}
	return c, nil
}

const noSuperuser = "the user of SCRATCH_DSN is no superuser of the scratch server, so the check cannot make the user that restores the dump"

const insufficientPrivilege = "42501"

const readInstance = "select concat_ws(' ', system_identifier, extract(epoch from pg_postmaster_start_time())) from pg_control_system()"

func (c *copies) sameServer(ctx context.Context) bool {
	conn, err := c.administer(ctx)
	if err != nil {
		return false
	}
	hangUp(ctx, conn)
	return true
}

type pinned struct{ address, instance string }

var errOtherServer = errors.New("the scratch server is another one than at the start")

func (p pinned) keep(config *pgx.ConnConfig) {
	if p.instance == "" {
		return
	}
	config.LookupFunc = func(context.Context, string) ([]string, error) { return []string{p.address}, nil }
	config.ValidateConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		answers, err := conn.Exec(ctx, readInstance).ReadAll()
		if err == nil && (len(answers) != 1 || len(answers[0].Rows) != 1 || string(answers[0].Rows[0][0]) != p.instance) {
			err = errOtherServer
		}
		return err
	}
}

func (p pinned) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	p.keep(data.ConnConfig)
	return ctx
}

func (pinned) TraceConnectEnd(context.Context, pgx.TraceConnectEndData) {}

func (pinned) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (pinned) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *copies) hire(ctx context.Context, conn *pgx.Conn) error {
	statements := []string{"create role " + c.worker.User + " login nosuperuser nocreatedb nocreaterole noreplication nobypassrls password '" + c.worker.Password + "'"}
	for _, name := range slices.Sorted(maps.Keys(quietServer)) {
		statements = append(statements, "alter role "+c.worker.User+" set "+name+" = '"+quietServer[name]+"'")
	}
	c.workerIs = true
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (c *copies) database(role string) string { return c.prefix + role }

func (c *copies) administer(ctx context.Context) (*pgx.Conn, error) {
	return c.administerIn(ctx, c.admin.Database)
}

func (c *copies) administerIn(ctx context.Context, database string) (*pgx.Conn, error) {
	config := c.admin.Copy()
	c.server.keep(config)
	config.Database = database
	maps.Copy(config.RuntimeParams, quietServer)
	return pgx.ConnectConfig(ctx, config)
}

func (c *copies) connect(ctx context.Context, role string) (*pgx.Conn, error) {
	config := c.worker.Copy()
	c.server.keep(config)
	config.Database = c.database(role)
	return pgx.ConnectConfig(ctx, config)
}

func hangUp(ctx context.Context, conn *pgx.Conn) { _ = conn.Close(context.WithoutCancel(ctx)) }

func (c *copies) dsn(role string) string {
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword(c.worker.User, c.worker.Password),
		Host: net.JoinHostPort(c.worker.Host, strconv.Itoa(int(c.worker.Port))), Path: "/" + c.database(role), RawQuery: "sslmode=" + c.tls}
	return dsn.String()
}

func (c *copies) direct(ctx context.Context, statement string) error {
	conn, err := c.administer(ctx)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	_, err = conn.Exec(ctx, statement)
	return err
}

const objectInUse = "55006"

func (c *copies) create(ctx context.Context, role, from string) error {
	source := "template0"
	if from != "" {
		source = c.database(from)
	}
	statement := "create database " + c.database(role) + " owner " + c.worker.User + " template " + source + " strategy file_copy"
	c.made[role] = true
	for attempt := 1; ; attempt++ {
		err := c.direct(ctx, statement)
		var refused *pgconn.PgError
		if err == nil || attempt == 10 || !errors.As(err, &refused) || refused.Code != objectInUse {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (c *copies) drop(ctx context.Context, role string) error {
	if !c.made[role] {
		return nil
	}
	err := c.direct(ctx, "drop database if exists "+c.database(role)+" with (force)")
	if err == nil {
		delete(c.made, role)
	}
	return err
}

func (c *copies) dropAll(ctx context.Context) {
	ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	for role := range c.made {
		if err := c.drop(ending, role); err != nil {
			c.report.note("the copy %s could not be dropped: %s", word(c.database(role)), c.report.names.cause(err))
		}
	}
	if c.workerIs {
		if err := c.direct(ending, "drop role if exists "+c.worker.User); err != nil {
			c.report.note("the user %s could not be dropped: %s", word(c.worker.User), c.report.names.cause(err))
		}
	}
}

func (c *copies) environment() []string {
	set := []string{"PATH=" + os.Getenv("PATH"), "PGHOST=" + c.worker.Host, "PGPORT=" + strconv.Itoa(int(c.worker.Port)),
		"PGUSER=" + c.worker.User, "PGPASSWORD=" + c.worker.Password, "PGSSLMODE=" + c.tls, "PGPASSFILE=" + os.DevNull}
	if c.server.address != "" {
		set = append(set, "PGHOSTADDR="+c.server.address)
	}
	if c.tls == "verify-full" {
		set = append(set, "PGSSLROOTCERT=system")
	}
	return set
}

func (c *copies) restore(ctx context.Context, role string, dump *passedDump) error {
	if err := c.create(ctx, role, ""); err != nil {
		return unknown("the scratch server makes no database: %s", c.report.names.cause(err))
	}
	if err := c.load(ctx, role, dump); err != nil {
		return err
	}
	return c.analyze(ctx, role)
}

const watched = "legion_store_check_login"

func (c *copies) watch(ctx context.Context, role string) error {
	return c.script(ctx, role, "create schema "+watched+"; create function "+watched+".same_server() returns event_trigger language plpgsql as $watch$ begin if ("+readInstance+") is distinct from "+
		"'"+c.server.instance+"' then raise exception 'the scratch server is another one than at the start'; end if; end $watch$; "+
		"create event trigger "+watched+" on login execute function "+watched+".same_server()")
}

func (c *copies) unwatch(ctx context.Context, role string) error {
	return c.script(ctx, role, "drop event trigger "+watched+"; drop schema "+watched+" cascade")
}

func (c *copies) script(ctx context.Context, role, statements string) error {
	conn, err := c.administerIn(ctx, c.database(role))
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	_, err = conn.PgConn().Exec(ctx, statements).ReadAll()
	return err
}

func (c *copies) load(ctx context.Context, role string, dump *passedDump, chosen ...string) error {
	if err := c.watch(ctx, role); err != nil {
		return unknown("the scratch server does not watch who connects to the copy: %s", c.report.names.cause(err))
	}
	arguments := append([]string{"--no-owner", "--no-privileges", "--exit-on-error", "--dbname=" + c.database(role)}, chosen...)
	command := exec.CommandContext(ctx, "pg_restore", append(arguments, dump.path)...)
	command.Env = c.environment()
	var says bytes.Buffer
	command.Stderr = &says
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit):
			return unknown("pg_restore does not run")
		case strings.Contains(says.String(), "connection to server"):
			return unknown("pg_restore does not connect to the scratch server")
		case strings.Contains(says.String(), "permission denied"):
			return unknown("the dump asks for more than its user may do on the scratch server, so it is not restored")
		}
		return unknown("pg_restore does not restore the dump (exit status %d)", exit.ExitCode())
	}
	return c.unwatch(ctx, role)
}

func (c *copies) analyze(ctx context.Context, role string) error {
	conn, err := c.connect(ctx, role)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	_, err = conn.Exec(ctx, "analyze")
	return err
}

func (c *copies) noteSize(ctx context.Context, role string) error {
	conn, err := c.connect(ctx, role)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	var bytes int64
	if err := conn.QueryRow(ctx, "select pg_database_size(current_database())").Scan(&bytes); err != nil {
		return err
	}
	c.report.note("copy %s (%s): %.1f MB", word(role), word(c.database(role)), float64(bytes)/(1<<20))
	return nil
}

type column struct {
	Name string `json:"name"`
	JSON bool   `json:"json"`
}

type table struct {
	schema, name string
	columns      []column
	key          []string
}

func (t *table) label() string {
	if t.schema == "public" {
		return t.name
	}
	return t.schema + "." + t.name
}

func (t *table) from() string { return pgx.Identifier{t.schema, t.name}.Sanitize() }

func (t *table) column(name string) *column {
	for i := range t.columns {
		if t.columns[i].Name == name {
			return &t.columns[i]
		}
	}
	return nil
}

func quote(name string) string { return pgx.Identifier{name}.Sanitize() }

const readTables = `select n.nspname::text, c.relname::text,
  (select coalesce(jsonb_agg(jsonb_build_object('name', a.attname, 'json', a.atttypid = 'jsonb'::regtype) order by a.attnum), '[]')
    from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped),
  (select coalesce(array_agg(a.attname::text order by k.place), '{}')
    from pg_index i cross join unnest(i.indkey::int2[]) with ordinality as k(attnum, place)
    join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
    where i.indrelid = c.oid and i.indisprimary)
from pg_class c join pg_namespace n on n.oid = c.relnamespace
where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
  and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
order by n.nspname, c.relname`

func tablesOf(ctx context.Context, conn *pgx.Conn) ([]*table, error) {
	rows, err := conn.Query(ctx, readTables)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*table, error) {
		var t table
		var columns []byte
		if err := row.Scan(&t.schema, &t.name, &columns, &t.key); err != nil {
			return nil, err
		}
		return &t, json.Unmarshal(columns, &t.columns)
	})
}

func countTables(ctx context.Context, conn *pgx.Conn) (map[string]int64, error) {
	tables, err := tablesOf(ctx, conn)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(tables))
	for _, t := range tables {
		var rows int64
		if err := conn.QueryRow(ctx, "select count(*) from "+t.from()).Scan(&rows); err != nil {
			return nil, err
		}
		counts[t.schema+"."+t.name] = rows
	}
	return counts, nil
}
