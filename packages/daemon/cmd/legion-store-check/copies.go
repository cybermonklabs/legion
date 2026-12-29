package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	server *pgx.ConnConfig
	prefix string
	made   map[string]bool
	report *report
}

func scratchConfig(dsn string) (*pgx.ConnConfig, error) {
	address, err := url.Parse(dsn)
	if err != nil || address.Scheme != "postgres" && address.Scheme != "postgresql" ||
		address.Hostname() == "" || address.Port() == "" || strings.Contains(address.Host, ",") {
		return nil, unknown("SCRATCH_DSN is no postgres:// URL that names one host and its port")
	}
	for name := range address.Query() {
		if name != "sslmode" && name != "connect_timeout" {
			return nil, unknown("SCRATCH_DSN sets a parameter other than sslmode and connect_timeout")
		}
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, unknown("SCRATCH_DSN is no PostgreSQL connection string")
	}
	return config, nil
}

var freshDatabases = []string{"postgres", "template0", "template1"}

func openCopies(ctx context.Context, dsn string, r *report) (*copies, error) {
	config, err := scratchConfig(dsn)
	if err != nil {
		return nil, err
	}
	if config.RuntimeParams == nil {
		config.RuntimeParams = map[string]string{}
	}
	config.RuntimeParams["timezone"] = "UTC"
	config.RuntimeParams["application_name"] = "legion-store-check"
	var mark [6]byte
	if _, err := rand.Read(mark[:]); err != nil {
		return nil, unknown("no random name for the copies")
	}
	c := &copies{server: config, prefix: "legion_store_check_" + hex.EncodeToString(mark[:]) + "_", made: map[string]bool{}, report: r}
	conn, err := c.connect(ctx, "")
	if err != nil {
		return nil, unknown("the scratch server does not answer: %s", cause(err))
	}
	defer hangUp(ctx, conn)
	var others int
	if err := conn.QueryRow(ctx, "select count(*) from pg_database where datname <> all($1::text[])", freshDatabases).Scan(&others); err != nil {
		return nil, unknown("the scratch server does not list its databases: %s", cause(err))
	}
	if others > 0 {
		return nil, unknown("the scratch server holds %d database(s) that a fresh server has not, so the check does not start on it", others)
	}
	return c, nil
}

func (c *copies) database(role string) string {
	if role == "" {
		return c.server.Database
	}
	return c.prefix + role
}

func (c *copies) connect(ctx context.Context, role string) (*pgx.Conn, error) {
	config := c.server.Copy()
	config.Database = c.database(role)
	return pgx.ConnectConfig(ctx, config)
}

func hangUp(ctx context.Context, conn *pgx.Conn) { _ = conn.Close(context.WithoutCancel(ctx)) }

func (c *copies) dsn(role string) string {
	values := url.Values{}
	values.Set("host", c.server.Host)
	values.Set("port", strconv.Itoa(int(c.server.Port)))
	values.Set("sslmode", c.tlsMode())
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword(c.server.User, c.server.Password), Path: "/" + c.database(role), RawQuery: values.Encode()}
	return dsn.String()
}

func (c *copies) tlsMode() string {
	if c.server.TLSConfig == nil {
		return "disable"
	}
	for _, fallback := range c.server.Fallbacks {
		if fallback.TLSConfig == nil {
			return "prefer"
		}
	}
	return "require"
}

func (c *copies) admin(ctx context.Context, statement string) error {
	conn, err := c.connect(ctx, "")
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
	statement := "create database " + c.database(role) + " template " + source + " strategy file_copy"
	c.made[role] = true
	for attempt := 1; ; attempt++ {
		err := c.admin(ctx, statement)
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
	err := c.admin(ctx, "drop database if exists "+c.database(role)+" with (force)")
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
			c.report.note("the copy %s could not be dropped: %s", c.database(role), cause(err))
		}
	}
}

func (c *copies) restore(ctx context.Context, role, dump string) error {
	if err := c.create(ctx, role, ""); err != nil {
		return unknown("the scratch server makes no database: %s", cause(err))
	}
	command := exec.CommandContext(ctx, "pg_restore", "--no-owner", "--no-privileges", "--exit-on-error", "--dbname="+c.database(role), dump)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "PGHOST=" + c.server.Host, "PGPORT=" + strconv.Itoa(int(c.server.Port)),
		"PGUSER=" + c.server.User, "PGPASSWORD=" + c.server.Password, "PGSSLMODE=" + c.tlsMode(), "PGPASSFILE=" + os.DevNull}
	var says bytes.Buffer
	command.Stderr = &says
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit):
			return unknown("pg_restore does not run")
		case strings.Contains(says.String(), "connection to server"):
			return unknown("pg_restore does not connect to the scratch server")
		case strings.Contains(says.String(), "valid archive"):
			return unknown("SNAPSHOT_DUMP is no archive that pg_restore reads")
		}
		return unknown("pg_restore does not restore the dump (exit status %d)", exit.ExitCode())
	}
	return c.analyze(ctx, role)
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
	conn, err := c.connect(ctx, "")
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	var bytes int64
	if err := conn.QueryRow(ctx, "select pg_database_size($1::text)", c.database(role)).Scan(&bytes); err != nil {
		return err
	}
	c.report.note("copy %s (%s): %.1f MB", role, c.database(role), float64(bytes)/(1<<20))
	return nil
}

type column struct {
	Name      string  `json:"name"`
	JSON      bool    `json:"json"`
	Generated bool    `json:"generated"`
	Default   *string `json:"default"`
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
  (select coalesce(jsonb_agg(jsonb_build_object('name', a.attname, 'json', a.atttypid = 'jsonb'::regtype,
      'generated', a.attgenerated <> '', 'default', pg_get_expr(d.adbin, d.adrelid)) order by a.attnum), '[]')
    from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
    where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped),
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

type fingerprint struct {
	rows int64
	hash string
}

func fingerprints(ctx context.Context, conn *pgx.Conn) (map[string]fingerprint, error) {
	tables, err := tablesOf(ctx, conn)
	if err != nil {
		return nil, err
	}
	prints := make(map[string]fingerprint, len(tables))
	for _, t := range tables {
		var p fingerprint
		if err := conn.QueryRow(ctx, `select count(*), coalesce(sum(hashtextextended((stored.*)::text, 0)::numeric), 0)::text from `+t.from()+` stored`).
			Scan(&p.rows, &p.hash); err != nil {
			return nil, err
		}
		prints[t.schema+"."+t.name] = p
	}
	return prints, nil
}

func differingTables(before, after map[string]fingerprint) []string {
	var differ []string
	for name, was := range before {
		if is, stands := after[name]; !stands {
			differ = append(differ, name+" is missing")
		} else if is != was {
			differ = append(differ, fmt.Sprintf("%s held %d rows and holds %d", name, was.rows, is.rows))
		}
	}
	for name := range after {
		if _, stood := before[name]; !stood {
			differ = append(differ, name+" is new")
		}
	}
	slices.Sort(differ)
	return differ
}

func constantDefault(expression string) bool {
	quoted := false
	for _, char := range strings.TrimSpace(expression) {
		switch {
		case char == '\'':
			quoted = !quoted
		case char == '(' && !quoted:
			return false
		}
	}
	return true
}
