package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	interruptChildDSN     = "LEGION_STORE_INTERRUPT_CHILD_DSN"
	interruptChildStage   = "LEGION_STORE_INTERRUPT_CHILD_STAGE"
	interruptChildWitness = "LEGION_STORE_INTERRUPT_CHILD_WITNESS"
	interruptChildServe   = "LEGION_STORE_INTERRUPT_CHILD_SERVE"
)

const (
	interruptProject   = "LEGION"
	interruptReached   = "interrupt-child: reached "
	interruptConverted = "interrupt-child: converted "
	interruptServed    = "interrupt-child: served epoch "
	interruptCommitted = "committed"
	interruptWitness   = "interrupt_witness"
	oldWriteClaim      = "legion-legion-legion-171-implementer"
)

const interruptSeed = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
values ('LEGION-161', 'LEGION-161', 'LEGION', 'a paused issue', 'implementing', 1, 'in_progress', 'R161', 1,
  'acme/widgets', 'acme/widgets', 'main');
insert into claims (token, project, tree, issue, role, generation, state, suspended_by, session, session_file, locator,
  launch_failures, prompt_failures, prompt_retires, uncertain_streak)
values ('legion-legion-legion-161-implementer', 'legion', 'LEGION-161', 'LEGION-161', 'implementer', 1, 'suspended', 'released',
  'ses_161', 'ses_161.jsonl', jsonb_build_object('runtime', 'tmux', 'claim', 'legion-legion-legion-161-implementer',
  'incarnation', '1:2'), 0, 0, 0, 0);
insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
select id, 'LEGION', 'legion-legion-legion-161-implementer', 'LEGION-161', 'implementer', '2026-12-20T06:00:00Z',
  '2026-12-20T06:05:00Z', 'stopped' from project_pauses;
update outbox set lease_token = 'lease-1060', lease_until = '2026-12-20T09:00:00Z' where id = 1060;
insert into leader (project, epoch) values ('LEGION', 1);`

const oldDaemonWrite = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
values ('LEGION-171', 'LEGION-171', 'LEGION', 'an issue the old daemon stopped', 'implementing', 1, 'in_progress', 'R171', 1,
  'acme/widgets', 'acme/widgets', 'main');
insert into claims (token, project, tree, issue, role, generation, state, suspended_by, stopped_at, session, session_file, locator,
  launch_failures, prompt_failures, prompt_retires, uncertain_streak)
values ('legion-legion-legion-171-implementer', 'legion', 'LEGION-171', 'LEGION-171', 'implementer', 1, 'suspended', 'operator',
  '2026-12-21T07:00:00Z', 'ses_171', 'ses_171.jsonl', jsonb_build_object('runtime', 'tmux',
  'claim', 'legion-legion-legion-171-implementer', 'incarnation', '7:1'), 0, 0, 0, 0);
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
values ('supervise', 'LEGION-171', '{"op":"start","tree":"LEGION-171","role":"implementer","generation":1,"wakeKind":"backstop","wakeDetail":"due"}',
  0, now(), '');`

var interruptClasses = []struct{ name, query string }{
	{"an operator's suspension", `select token from claim_holds where class = 'operator' and token = 'legion-legion-legion-101-implementer'`},
	{"a controller's suspension", `select token from claim_holds where class = 'controller' and token = 'legion-legion-legion-101-tester'`},
	{"a claims stop with its mark", `select row_key from upgrade_archived_rows where relation = 'outbox' and reason = 'superseded' and row_key = '1070'`},
	{"a launch_uncertain claim", `select claim_token from effect_reconciliations where operation = 'launch_uncertain'
		and claim_token = 'legion-legion-legion-151-implementer'`},
	{"an idle release in flight", `select claim_token from release_obligations where kind = 'idle' and issue = 'LEGION-131'`},
	{"a pause with a released claim", `select claim from project_pause_stops where launch_owed and claim = 'legion-legion-legion-161-implementer'`},
	{"a backstop wake start", `select id::text from outbox where id = 1050 and payload->>'wakeKind' is null
		union all select row_key from upgrade_archived_rows where relation = 'outbox' and row_key = '1050'`},
	{"a releaseResume start", `select row_key from upgrade_captured_rows where relation = 'outbox' and row_key = '1010'
		and (row_image->'payload'->>'releaseResume')::boolean`},
	{"an exitWake start", `select row_key from upgrade_captured_rows where relation = 'outbox' and row_key = '1061'
		and (row_image->'payload'->>'exitWake')::boolean`},
	{"a leased suspend row", `select lease_token from effect_reconciliations where operation = 'suspend' and lease_token = 'lease-1060'`},
	{"a held task", `select issue from person_holds where issue = 'LEGION-112' and task = 'a'`},
	{"an issue held at its own phase", `select issue from person_holds where issue = 'LEGION-111' and task = ''`},
}

var conversionRecords = []string{
	"upgrade_cutover", "upgrade_captured_rows", "upgrade_inserted_rows", "upgrade_captured_values", "upgrade_archived_rows",
	"upgrade_join_wait_tasks", "claim_holds", "person_holds", "release_obligations", "effect_reconciliations",
}

// TestAnInterruptedConversionsChildProcess is the process the interruption tests start and kill: with
// LEGION_STORE_INTERRUPT_CHILD_DSN set it boots the store as a daemon of LEGION does, through
// MigrateForBoot, and holds at the conversion stage LEGION_STORE_INTERRUPT_CHILD_STAGE names, or after
// MigrateForBoot returned where that stage is "committed". Without that variable it does nothing.
func TestAnInterruptedConversionsChildProcess(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv(interruptChildDSN)
	if dsn == "" {
		return
	}
	ctx := t.Context()
	stage := os.Getenv(interruptChildStage)
	st, err := OpenGated(ctx, dsn, pg.Gate{Project: interruptProject}, nil)
	if err != nil {
		t.Fatalf("open the store as a daemon of %s: %v", interruptProject, err)
	}
	defer st.Close()
	hold, err := st.TakeProject(ctx, interruptProject, ProjectLockOptions{IdleBound: time.Minute})
	if err != nil {
		t.Fatalf("take the hold of %s: %v", interruptProject, err)
	}
	defer func() { _ = hold.Release(context.WithoutCancel(ctx)) }()
	if stage != "" && stage != interruptCommitted {
		onConversionStage(t, interruptProject, func(ctx context.Context, _ *upgradeConversion, reached string) {
			if reached != stage {
				return
			}
			if os.Getenv(interruptChildWitness) != "" {
				writeBesideTheConversion(ctx, t, st, stage)
			}
			fmt.Println(interruptReached + reached)
			select {}
		})
	}
	applied, err := st.MigrateForBoot(ctx, interruptProject)
	if err != nil {
		t.Fatalf("the boot's migration: %v", err)
	}
	fmt.Println(interruptConverted + strconv.Itoa(applied))
	if stage == interruptCommitted {
		select {}
	}
	if os.Getenv(interruptChildServe) == "" {
		return
	}
	epoch, err := st.PG().TakeEpoch(ctx)
	if err != nil {
		t.Fatalf("take the leader epoch after the migration: %v", err)
	}
	if _, err := st.RecordBoot(ctx, interruptProject, time.Now().UTC()); err != nil {
		t.Fatalf("the first gated write after the migration: %v", err)
	}
	fmt.Println(interruptServed + strconv.FormatInt(epoch.Epoch, 10))
}

func writeBesideTheConversion(ctx context.Context, t *testing.T, st *Store, stage string) {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open a session beside the conversion: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	for _, statement := range []string{
		"create table " + interruptWitness + " (written_at_stage text not null)",
		"insert into " + interruptWitness + " values ('" + stage + "')",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("write beside the conversion: %v", err)
		}
	}
}

type childOutput struct {
	mu      sync.Mutex
	text    strings.Builder
	changed chan struct{}
}

func (o *childOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	o.text.Write(p)
	o.mu.Unlock()
	select {
	case o.changed <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (o *childOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (o *childOutput) after(prefix string) (string, bool) {
	for line := range strings.Lines(o.String()) {
		if rest, found := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix); found {
			return rest, true
		}
	}
	return "", false
}

type interruptChild struct {
	cmd            *exec.Cmd
	stdout, stderr *childOutput
	done           chan struct{}
	err            error
	started        time.Time
}

func startInterruptChild(t *testing.T, dsn string, env ...string) *interruptChild {
	t.Helper()
	if os.Getenv(interruptChildDSN) != "" {
		t.Fatalf("this process carries %s, so it is a conversion child and starts no child of its own", interruptChildDSN)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	timeout := 10 * time.Minute
	if deadline, bounded := t.Deadline(); bounded {
		timeout = max(time.Until(deadline).Truncate(time.Second), time.Second)
	}
	child := &interruptChild{
		stdout: &childOutput{changed: make(chan struct{}, 1)},
		stderr: &childOutput{changed: make(chan struct{}, 1)},
		done:   make(chan struct{}),
	}
	child.cmd = exec.Command(self, "-test.run=^TestAnInterruptedConversionsChildProcess$", "-test.count=1",
		"-test.timeout="+timeout.String())
	child.cmd.Env = append(os.Environ(), append([]string{"TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=", "TEST_SHARD_STATUS_FILE=",
		interruptChildDSN + "=" + dsn}, env...)...)
	child.cmd.Stdout, child.cmd.Stderr = child.stdout, child.stderr
	if err := child.cmd.Start(); err != nil {
		t.Fatalf("start the conversion child: %v", err)
	}
	child.started = time.Now()
	go func() {
		child.err = child.cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() {
		select {
		case <-child.done:
		default:
			_ = child.cmd.Process.Signal(syscall.SIGKILL)
			<-child.done
		}
		if t.Failed() {
			t.Logf("the conversion child started at %s ended (%v)\n%s", child.started.UTC().Format(time.TimeOnly), child.err, child.describe())
		}
	})
	return child
}

func (c *interruptChild) describe() string {
	return "stdout:\n" + c.stdout.String() + "\nstderr:\n" + c.stderr.String()
}

type childLine struct {
	rest    string
	printed bool
}

func (c *interruptChild) await(t *testing.T, prefix string) string {
	t.Helper()
	line := make(chan childLine, 1)
	go func() {
		for {
			if rest, printed := c.stdout.after(prefix); printed {
				line <- childLine{rest: rest, printed: true}
				return
			}
			select {
			case <-c.stdout.changed:
			case <-c.done:
				rest, printed := c.stdout.after(prefix)
				line <- childLine{rest: rest, printed: printed}
				return
			}
		}
	}()
	got := testwait.Receive(t, fmt.Sprintf("the conversion child started at %s to print %q", c.started.UTC().Format(time.TimeOnly), prefix), line)
	if !got.printed {
		t.Fatalf("the conversion child ended (%v) before it printed %q\n%s", c.err, prefix, c.describe())
	}
	return got.rest
}

func (c *interruptChild) finish(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the conversion child to exit", c.done)
	if c.err != nil {
		t.Fatalf("the conversion child failed: %v\n%s", c.err, c.describe())
	}
}

func (c *interruptChild) kill(t *testing.T) {
	t.Helper()
	if err := c.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("send SIGKILL to the conversion child: %v", err)
	}
	testwait.Receive(t, "the killed conversion child to exit", c.done)
	var exit *exec.ExitError
	if !errors.As(c.err, &exit) {
		t.Fatalf("the conversion child ended %v, want killed by SIGKILL\n%s", c.err, c.describe())
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the conversion child ended %v, want killed by SIGKILL\n%s", c.err, c.describe())
	}
}

func interruptTemplate(t *testing.T) string {
	t.Helper()
	template := preservationTemplate(t)
	conn, err := pgx.Connect(t.Context(), plainURL(t, template))
	if err != nil {
		t.Fatalf("connect to the template: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if _, err := conn.Exec(t.Context(), interruptSeed, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed the classes the preservation seed lacks: %v", err)
	}
	return template
}

func plainURL(t *testing.T, dsn string) string {
	t.Helper()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx refuses the store's connection: %v", err)
	}
	plain, err := testdb.DatabaseURL(dsn, config.ConnConfig.Database)
	if err != nil {
		t.Fatalf("name the store's database without pool settings: %v", err)
	}
	return plain
}

type storeImage struct {
	instrument string
	schema     string
	data       string
	leader     []string
	versions   []string
}

func imageOf(t *testing.T, st *Store, dsn string) storeImage {
	t.Helper()
	image := storeImage{
		leader:   rowsAsText(t, st, `select project || ' ' || epoch::text || ' ' || coalesce(boot::text, '-') from leader order by project`),
		versions: schemaVersionRows(t, st),
	}
	if tool, err := exec.LookPath("pg_dump"); err == nil {
		image.instrument = "pg_dump (" + tool + ")"
		plain := plainURL(t, dsn)
		var data string
		var dataErr error
		dumped := make(chan struct{})
		go func() {
			defer close(dumped)
			data, dataErr = pgDump(t.Context(), tool, plain, "--data-only", "--inserts")
		}()
		schema, schemaErr := pgDump(t.Context(), tool, plain, "--schema-only")
		<-dumped
		if err := errors.Join(schemaErr, dataErr); err != nil {
			t.Fatal(err)
		}
		image.schema, image.data = schema, sortedInserts(data)
		return image
	}
	image.instrument = "catalog snapshot (no pg_dump on PATH)"
	image.schema, image.data = catalogSnapshot(t, dsn)
	return image
}

func pgDump(ctx context.Context, tool, plain string, parts ...string) (string, error) {
	command := exec.CommandContext(ctx, tool, append([]string{"--no-owner", "--no-acl", "--dbname", plain}, parts...)...)
	command.Env = append(os.Environ(), "PGTZ=UTC")
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("pg_dump %v: %w\n%s", parts, err, exit.Stderr)
		}
		return "", fmt.Errorf("pg_dump %v: %w", parts, err)
	}
	var kept strings.Builder
	for line := range strings.Lines(string(output)) {
		if !strings.HasPrefix(line, `\restrict `) && !strings.HasPrefix(line, `\unrestrict `) {
			kept.WriteString(line)
		}
	}
	return kept.String(), nil
}

func dumpStatements(dump string) []string {
	var statements []string
	var current strings.Builder
	quoted := false
	for line := range strings.Lines(dump) {
		if current.Len() == 0 && (strings.HasPrefix(line, "--") || strings.TrimSpace(line) == "") {
			statements = append(statements, line)
			continue
		}
		current.WriteString(line)
		if strings.Count(line, "'")%2 == 1 {
			quoted = !quoted
		}
		if !quoted && strings.HasSuffix(strings.TrimRight(line, "\n"), ";") {
			statements = append(statements, current.String())
			current.Reset()
		}
	}
	if current.Len() > 0 {
		statements = append(statements, current.String())
	}
	return statements
}

func sortedInserts(dump string) string {
	statements := dumpStatements(dump)
	for start := 0; start < len(statements); {
		if !strings.HasPrefix(statements[start], "INSERT INTO ") {
			start++
			continue
		}
		end := start
		for end < len(statements) && strings.HasPrefix(statements[end], "INSERT INTO ") {
			end++
		}
		slices.Sort(statements[start:end])
		start = end
	}
	return strings.Join(statements, "")
}

const catalogHome = `with home as (
		select c.relnamespace as oid from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = 'schema_version' and n.nspname = any (current_schemas(true))
		order by array_position(current_schemas(true), n.nspname) limit 1) `

var catalogParts = []struct{ name, query string }{
	{"relation", catalogHome + `select c.relkind::text || ' ' || c.relname::text from pg_class c, home
		where c.relnamespace = home.oid and c.relkind in ('r', 'p', 'v', 'm', 'S', 'f') order by 1`},
	{"column", catalogHome + `select c.relname::text || '.' || a.attname::text || ' ' || format_type(a.atttypid, a.atttypmod)
		|| case when a.attnotnull then ' not null' else '' end
		|| coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
		|| case when a.attidentity <> '' then ' identity ' || a.attidentity::text else '' end
		|| case when a.attgenerated <> '' then ' generated ' || a.attgenerated::text else '' end
		from pg_attribute a join pg_class c on c.oid = a.attrelid join home on c.relnamespace = home.oid
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attnum > 0 and not a.attisdropped and c.relkind in ('r', 'p', 'v', 'm', 'f')
		order by c.relname, a.attnum`},
	{"constraint", catalogHome + `select k.conrelid::regclass::text || ' ' || k.conname::text || ' ' || pg_get_constraintdef(k.oid)
		from pg_constraint k, home where k.connamespace = home.oid order by 1`},
	{"index", catalogHome + `select pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid, home
		where c.relnamespace = home.oid order by 1`},
	{"trigger", catalogHome + `select pg_get_triggerdef(g.oid) from pg_trigger g join pg_class c on c.oid = g.tgrelid, home
		where not g.tgisinternal and c.relnamespace = home.oid order by 1`},
	{"function", catalogHome + `select pg_get_functiondef(p.oid) from pg_proc p, home
		where p.pronamespace = home.oid and p.prokind in ('f', 'p') order by 1`},
	{"view", catalogHome + `select c.relname::text || ' ' || pg_get_viewdef(c.oid) from pg_class c, home
		where c.relnamespace = home.oid and c.relkind in ('v', 'm') order by 1`},
}

func catalogSnapshot(t *testing.T, dsn string) (schema, data string) {
	t.Helper()
	ctx := t.Context()
	config, err := pgx.ParseConfig(plainURL(t, dsn))
	if err != nil {
		t.Fatalf("pgx refuses the store's connection: %v", err)
	}
	config.RuntimeParams["timezone"] = "UTC"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to take the catalog snapshot: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	read := func(query string, args ...any) []string {
		rows, err := conn.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("take the catalog snapshot: %q: %v", query, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("take the catalog snapshot: %q: %v", query, err)
		}
		return texts
	}
	var schemaText, dataText strings.Builder
	for _, part := range catalogParts {
		for _, line := range read(part.query) {
			schemaText.WriteString(part.name + " " + line + "\n")
		}
	}
	for _, sequence := range read(catalogHome + `select quote_ident(c.relname) from pg_class c, home
		where c.relnamespace = home.oid and c.relkind = 'S' order by 1`) {
		for _, value := range read(`select last_value::text || ' ' || is_called::text from ` + sequence) {
			dataText.WriteString("sequence " + sequence + " " + value + "\n")
		}
	}
	for _, table := range read(catalogHome + `select c.oid::regclass::text from pg_class c, home
		where c.relnamespace = home.oid and c.relkind in ('r', 'p') order by c.relname`) {
		order := "1"
		if keys := read(`select quote_ident(a.attname) from pg_index i join pg_attribute a on a.attrelid = i.indrelid
			and a.attnum = any (i.indkey) where i.indrelid = $1::regclass and i.indisprimary
			order by array_position(i.indkey, a.attnum)`, table); len(keys) > 0 {
			order = "r." + strings.Join(keys, ", r.") + ", 1"
		}
		for _, row := range read(`select to_jsonb(r)::text from ` + table + ` r order by ` + order) {
			dataText.WriteString("row " + table + " " + row + "\n")
		}
	}
	return schemaText.String(), dataText.String()
}

func lineDifferences(part, before, after string) []string {
	count := map[string]int{}
	for line := range strings.Lines(before) {
		count[strings.TrimSuffix(line, "\n")]++
	}
	for line := range strings.Lines(after) {
		count[strings.TrimSuffix(line, "\n")]--
	}
	var differences []string
	for line, n := range count {
		for ; n > 0; n-- {
			differences = append(differences, part+" - "+line)
		}
		for ; n < 0; n++ {
			differences = append(differences, part+" + "+line)
		}
	}
	slices.Sort(differences)
	return differences
}

func (a storeImage) differences(b storeImage) []string {
	return slices.Concat(
		lineDifferences("schema", a.schema, b.schema),
		lineDifferences("data", a.data, b.data),
		lineDifferences("leader", strings.Join(a.leader, "\n"), strings.Join(b.leader, "\n")),
		lineDifferences("schema_version", strings.Join(a.versions, "\n"), strings.Join(b.versions, "\n")),
	)
}

func summarised(differences []string) string {
	const shownLines, shownBytes = 40, 400
	var shown []string
	for _, line := range differences[:min(len(differences), shownLines)] {
		if len(line) > shownBytes {
			line = line[:shownBytes] + "…"
		}
		shown = append(shown, line)
	}
	if len(differences) > shownLines {
		shown = append(shown, fmt.Sprintf("… and %d more", len(differences)-shownLines))
	}
	return strings.Join(shown, "\n")
}

func differencesIn(differences []string, part, word string) bool {
	return slices.ContainsFunc(differences, func(line string) bool {
		return strings.HasPrefix(line, part+" ") && strings.Contains(line, word)
	})
}

var (
	conversionStamp  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::?\d{2})?)?`)
	conversionMillis = regexp.MustCompile(`\b1\d{12}\b`)
)

func stampTime(stamp string) (time.Time, bool) {
	text := strings.Replace(stamp, " ", "T", 1)
	if zone := len(text) - 3; zone > 0 && (text[zone] == '+' || text[zone] == '-') {
		text += ":00"
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

func withoutConversionMarks(text string, ids []string, since time.Time) string {
	for _, id := range ids {
		text = strings.ReplaceAll(text, id, "<conversion id>")
	}
	text = conversionStamp.ReplaceAllStringFunc(text, func(stamp string) string {
		if at, ok := stampTime(stamp); ok && !at.Before(since) {
			return "<time a conversion wrote>"
		}
		return stamp
	})
	from, to := since.UnixMilli(), since.Add(30*24*time.Hour).UnixMilli()
	return conversionMillis.ReplaceAllStringFunc(text, func(number string) string {
		if millis, err := strconv.ParseInt(number, 10, 64); err == nil && millis >= from && millis <= to {
			return "<time a conversion wrote>"
		}
		return number
	})
}

type interruptStore struct {
	dsn string
	st  *Store
}

func cloneInterruptStore(t *testing.T, template string) interruptStore {
	t.Helper()
	dsn := cloneDatabase(t, template)
	st, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the cloned store: %v", err)
	}
	t.Cleanup(st.Close)
	return interruptStore{dsn: dsn, st: st}
}

func (s interruptStore) image(t *testing.T) storeImage {
	t.Helper()
	return imageOf(t, s.st, s.dsn)
}

func (s interruptStore) convertedImage(t *testing.T, since time.Time) storeImage {
	t.Helper()
	image := s.image(t)
	ids := rowsAsText(t, s.st, `select conversion_id::text from upgrade_cutover order by conversion_id`)
	image.schema = withoutConversionMarks(image.schema, ids, since)
	image.data = withoutConversionMarks(image.data, ids, since)
	return image
}

func (s interruptStore) now(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := s.st.Pool().QueryRow(t.Context(), "select clock_timestamp()").Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func (s interruptStore) convert(t *testing.T, env ...string) int {
	t.Helper()
	child := startInterruptChild(t, s.dsn, env...)
	applied := child.await(t, interruptConverted)
	child.finish(t)
	count, err := strconv.Atoi(applied)
	if err != nil {
		t.Fatalf("the conversion child printed %q as its applied count", applied)
	}
	return count
}

func (s interruptStore) serve(t *testing.T) (applied int, epoch string) {
	t.Helper()
	child := startInterruptChild(t, s.dsn, interruptChildServe+"=1")
	converted := child.await(t, interruptConverted)
	epoch = child.await(t, interruptServed)
	child.finish(t)
	applied, err := strconv.Atoi(converted)
	if err != nil {
		t.Fatalf("the booting child printed %q as its applied count", converted)
	}
	return applied, epoch
}

const conversionBackend = `select a.pid, a.state, a.backend_xid is not null from pg_stat_activity a
	where a.pid = (` + migrationLockHolder + `)`

const lockedByOthers = `select count(*) from pg_locks l
	where l.database = (select oid from pg_database where datname = current_database()) and l.pid <> pg_backend_pid()`

func (s interruptStore) killAt(t *testing.T, stage string, env ...string) {
	t.Helper()
	child := startInterruptChild(t, s.dsn, append([]string{interruptChildStage + "=" + stage}, env...)...)
	if stage == interruptCommitted {
		child.await(t, interruptConverted)
		child.kill(t)
		s.awaitNoOtherSession(t, 0)
		return
	}
	if reached := child.await(t, interruptReached); reached != stage {
		t.Fatalf("the conversion child stopped at %q, want %q", reached, stage)
	}
	var pid int32
	var state string
	var wrote bool
	if err := s.st.Pool().QueryRow(t.Context(), conversionBackend).Scan(&pid, &state, &wrote); err != nil {
		t.Fatalf("read the backend of the conversion held at %s: %v", stage, err)
	}
	if state != "idle in transaction" || !wrote {
		t.Fatalf("the conversion held at %s has a backend %q that wrote = %t, want an open transaction that wrote", stage, state, wrote)
	}
	child.kill(t)
	s.awaitNoOtherSession(t, pid)
}

func (s interruptStore) awaitNoOtherSession(t *testing.T, pid int32) {
	t.Helper()
	testwait.Eventually(t, "the killed child's backends to end and their locks to go", func() bool {
		var backends, locks int
		if err := s.st.Pool().QueryRow(t.Context(), "select count(*) from pg_stat_activity where pid = $1", pid).Scan(&backends); err != nil {
			t.Fatalf("look for the killed conversion's backend: %v", err)
		}
		if err := s.st.Pool().QueryRow(t.Context(), lockedByOthers).Scan(&locks); err != nil {
			t.Fatalf("count the locks other sessions hold: %v", err)
		}
		return backends == 0 && locks == 0
	})
}

func (s interruptStore) convertedOnce(t *testing.T) []string {
	t.Helper()
	var faults []string
	cutovers := rowsAsText(t, s.st, `select conversion_id::text || ' ' || state from upgrade_cutover`)
	if len(cutovers) != 1 || !strings.HasSuffix(cutovers[0], " converted") {
		return append(faults, fmt.Sprintf("upgrade_cutover holds %q, want one converted row", cutovers))
	}
	id := strings.TrimSuffix(cutovers[0], " converted")
	var union []string
	for _, table := range conversionRecords {
		union = append(union, "select conversion_id::text as id from "+table)
	}
	if ids := rowsAsText(t, s.st, `select distinct id from (`+strings.Join(union, " union all ")+`) a order by 1`); !slices.Equal(ids, []string{id}) {
		faults = append(faults, fmt.Sprintf("the conversion's records name the conversions %q, want only %s", ids, id))
	}
	return faults
}

func (s interruptStore) records(t *testing.T) []string {
	t.Helper()
	var image []string
	for _, table := range conversionRecords {
		if !tableHeld(t, s.st, table) {
			image = append(image, table+" absent")
			continue
		}
		for _, row := range rowsAsText(t, s.st, `select to_jsonb(r)::text from `+table+` r order by 1`) {
			image = append(image, table+" "+row)
		}
	}
	return image
}

type interruptRig struct {
	template string
	since    time.Time
	applied  int
	want     storeImage
}

func newInterruptRig(t *testing.T) *interruptRig {
	t.Helper()
	template := interruptTemplate(t)
	never := cloneInterruptStore(t, template)
	since := never.now(t)
	before := never.image(t)
	t.Logf("each logical dump of %s is a %s", t.Name(), before.instrument)
	applied := never.convert(t)
	moved := before.differences(never.image(t))
	for _, part := range []string{"schema", "data", "leader", "schema_version"} {
		if !slices.ContainsFunc(moved, func(line string) bool { return strings.HasPrefix(line, part+" ") }) {
			t.Errorf("control: a conversion that commits left the %s of the dump as it was, so an unchanged %s shows nothing", part, part)
		}
	}
	if got := rowsAsText(t, never.st, `select epoch::text from leader where project = $1`, interruptProject); !slices.Equal(got, []string{"2"}) {
		t.Errorf("control: the committed conversion left the epoch of %s at %v, want 2", interruptProject, got)
	}
	for _, class := range interruptClasses {
		if len(rowsAsText(t, never.st, class.query)) == 0 {
			t.Errorf("the converted fixture keeps no record of %s, so no comparison can see that class lost", class.name)
		}
	}
	return &interruptRig{template: template, since: since, applied: applied, want: never.convertedImage(t, since)}
}

func (r *interruptRig) interruptAt(t *testing.T, stage string) {
	t.Helper()
	killed := cloneInterruptStore(t, r.template)
	before := killed.image(t)
	killed.killAt(t, stage)
	if differences := before.differences(killed.image(t)); len(differences) > 0 {
		t.Errorf("killed at %s before its commit, the conversion changed the store's dump:\n%s", stage, summarised(differences))
	}
	if applied := killed.convert(t); applied != r.applied {
		t.Errorf("the boot after a kill at %s applied %d migrations, want the %d a conversion never killed applies", stage, applied, r.applied)
	}
	for _, fault := range killed.convertedOnce(t) {
		t.Errorf("after a kill at %s: %s", stage, fault)
	}
	if differences := r.want.differences(killed.convertedImage(t, r.since)); len(differences) > 0 {
		t.Errorf("the boot after a kill at %s converted the store otherwise than a conversion never killed:\n%s", stage, summarised(differences))
	}
}

func eachPoint(t *testing.T, points []string, at func(t *testing.T, point string)) {
	t.Helper()
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			at(t, point)
		})
	}
}

func capturePoints(t *testing.T) []string {
	t.Helper()
	for _, migration := range embedded(t) {
		if !slices.Contains(sOldVersions, migration.Version) {
			return []string{"before:" + strconv.Itoa(migration.Version), "after:20261225235258", "after:20261225235259", "after:20261225235301"}
		}
	}
	t.Fatal("the old release's versions leave nothing pending")
	return nil
}

var finalPoints = []string{"after:20261225235304", "repaired", "commit"}

// A boot that converts a store the 6ca8f1c4 daemon wrote, killed with SIGKILL while the conversion
// captures, after the capture of the first pending file and after …258, …259 and …301, leaves the
// store's logical dump byte-identical, sequences, leader epochs and schema_version included. The next
// boot, in a fresh process, converts it once, to the store a conversion that was never killed makes.
// A conversion that commits changes every part of the dump.
func TestAConversionKilledWhileItCapturesLeavesTheStoreAsItWasAndTheNextBootConvertsItOnce(t *testing.T) {
	t.Parallel()
	rig := newInterruptRig(t)
	eachPoint(t, capturePoints(t), rig.interruptAt)
}

// The same holds for a kill after …304, after the final repair step and its check, and just before
// COMMIT, once every epoch is fenced. A conversion of the same store that lost one operator's stop
// converts otherwise, so the comparison with the conversion never killed sees a lost hold.
func TestAConversionKilledAfterItsLastFileLeavesTheStoreAsItWasAndTheNextBootConvertsItOnce(t *testing.T) {
	t.Parallel()
	rig := newInterruptRig(t)
	lost := cloneInterruptStore(t, rig.template)
	execAll(t, lost.st, `update claims set suspended_by = 'daemon' where token = 'legion-legion-legion-101-implementer'`)
	lost.convert(t)
	if differences := rig.want.differences(lost.convertedImage(t, rig.since)); !differencesIn(differences, "data", "claim_holds") {
		t.Errorf("control: a conversion of a store that lost an operator's stop compares with the conversion never killed as\n%s\nwant its missing hold", summarised(differences))
	}
	eachPoint(t, finalPoints, rig.interruptAt)
}

// At each point those tests kill the conversion, a write committed beside it, on a session of its
// own, changes the dump: the check that the killed conversion left the dump as it was can see a
// change made at that point.
func TestAWriteBesideAConversionHeldAtEachPointChangesTheDump(t *testing.T) {
	t.Parallel()
	template := interruptTemplate(t)
	eachPoint(t, append(capturePoints(t), finalPoints...), func(t *testing.T, point string) {
		witnessed := cloneInterruptStore(t, template)
		before := witnessed.image(t)
		witnessed.killAt(t, point, interruptChildWitness+"=1")
		differences := before.differences(witnessed.image(t))
		if !differencesIn(differences, "schema", interruptWitness) || !differencesIn(differences, "data", point) {
			t.Errorf("a write committed beside the conversion held at %s left the dump differences\n%s\nwant its table and its row", point, summarised(differences))
		}
	})
}

// A boot killed after the conversion's COMMIT returned, before anything else it would write, leaves
// a converted store: the next boot finds the cutover row converted, applies nothing, captures
// nothing again, takes the next epoch and writes. Its control is a boot after a kill just before
// COMMIT, which converts and captures.
func TestAConversionKilledAfterItsCommitLeavesAStoreTheNextBootServesWithoutCapturingAgain(t *testing.T) {
	t.Parallel()
	template := interruptTemplate(t)
	for _, row := range []struct {
		name, stage string
		converted   bool
	}{
		{name: "killed after COMMIT returned", stage: interruptCommitted, converted: true},
		{name: "control: killed just before COMMIT", stage: "commit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := cloneInterruptStore(t, template)
			s.killAt(t, row.stage)
			records := s.records(t)
			epoch := rowsAsText(t, s.st, `select epoch::text from leader where project = $1`, interruptProject)
			boots := rowsAsText(t, s.st, `select count(*)::text from daemon_boot where project = $1`, interruptProject)

			applied, served := s.serve(t)

			capturedAgain := lineDifferences("records", strings.Join(records, "\n"), strings.Join(s.records(t), "\n"))
			if faults := s.convertedOnce(t); len(faults) > 0 {
				t.Errorf("after the next boot: %v", faults)
			}
			if got := rowsAsText(t, s.st, `select epoch::text from leader where project = $1`, interruptProject); !slices.Equal(got, []string{served}) {
				t.Errorf("the leader epoch of %s is %v after the next boot, want the %s it took", interruptProject, got, served)
			}
			if got := rowsAsText(t, s.st, `select count(*)::text from daemon_boot where project = $1`, interruptProject); slices.Equal(got, boots) {
				t.Errorf("the next boot's gated write left %v boot rows of %s, want one more", got, interruptProject)
			}
			if !row.converted {
				if applied == 0 || len(capturedAgain) == 0 {
					t.Errorf("control: the boot after a kill before COMMIT applied %d migrations and changed %d records, want a conversion that captures", applied, len(capturedAgain))
				}
				return
			}
			if !slices.Equal(epoch, []string{"2"}) {
				t.Errorf("the kill after COMMIT left the epoch of %s at %v, want the 2 the conversion committed", interruptProject, epoch)
			}
			if applied != 0 || len(capturedAgain) > 0 {
				t.Errorf("the next boot of a converted store applied %d migrations and changed the conversion's records:\n%s", applied, summarised(capturedAgain))
			}
			if served != "3" {
				t.Errorf("the next boot took the epoch %s, want 3: the conversion's 2 taken once more", served)
			}
		})
	}
}

// After a kill before COMMIT, the 6ca8f1c4 daemon may boot and write before the upgrade runs again.
// SQL stands in for that daemon: it takes its epoch as that daemon does and commits an operator's
// stop and a backstop wake. The next upgrade captures that write and converts once: the stop becomes
// a hold and the epoch moves past the old daemon's. Its control is the same upgrade with no old write,
// which holds no such claim.
func TestAnUpgradeAgainAfterTheOldDaemonWroteCapturesItsWriteAndConvertsOnce(t *testing.T) {
	t.Parallel()
	template := interruptTemplate(t)
	for _, row := range []struct {
		name      string
		oldWrites bool
	}{
		{name: "the old daemon wrote", oldWrites: true},
		{name: "control: the old daemon wrote nothing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := cloneInterruptStore(t, template)
			before := s.image(t)
			s.killAt(t, "after:20261225235301")
			if differences := before.differences(s.image(t)); len(differences) > 0 {
				t.Errorf("killed before its commit, the conversion changed the store's dump:\n%s", summarised(differences))
			}
			wantHolds, wantCaptured, wantEpoch := []string{}, []string{}, "2"
			if row.oldWrites {
				if err := oldBootEpoch(t, s.st, interruptProject); err != nil {
					t.Fatalf("the 6ca8f1c4 daemon's epoch after the killed conversion: %v", err)
				}
				execAll(t, s.st, oldDaemonWrite)
				wantHolds, wantCaptured, wantEpoch = []string{oldWriteClaim + " operator 7:1"}, []string{"backstop"}, "3"
			}

			applied := s.convert(t)

			if applied == 0 {
				t.Error("the upgrade after the old daemon's write applied nothing, want the conversion")
			}
			if faults := s.convertedOnce(t); len(faults) > 0 {
				t.Errorf("after the upgrade: %v", faults)
			}
			if got := rowsAsText(t, s.st, `select token || ' ' || class || ' ' || incarnation from claim_holds where token = $1`, oldWriteClaim); !slices.Equal(got, wantHolds) {
				t.Errorf("the upgrade holds %q for the claim the old daemon stopped, want %q", got, wantHolds)
			}
			if got := rowsAsText(t, s.st, `select row_image->'payload'->>'wakeKind' from upgrade_captured_rows
				where relation = 'outbox' and row_image->>'issue' = 'LEGION-171' group by 1`); !slices.Equal(got, wantCaptured) {
				t.Errorf("the capture holds the old daemon's starts %q, want %q", got, wantCaptured)
			}
			if got := rowsAsText(t, s.st, `select epoch::text from leader where project = $1`, interruptProject); !slices.Equal(got, []string{wantEpoch}) {
				t.Errorf("the epoch of %s after the upgrade is %v, want %s", interruptProject, got, wantEpoch)
			}
		})
	}
}
