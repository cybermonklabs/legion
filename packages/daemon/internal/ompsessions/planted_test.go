package ompsessions

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func dropRole(t *testing.T, admin *pgx.Conn, role string, revokes ...string) {
	t.Helper()
	statements := append(slices.Clone(revokes), "SET ROLE "+role, "DROP OWNED BY "+role, "RESET ROLE", "DROP ROLE "+role)
	for _, statement := range statements {
		if _, err := admin.Exec(context.Background(), statement); err != nil {
			t.Errorf("drop the test's role: %s: %v", statement, err)
			_, _ = admin.Exec(context.Background(), "RESET ROLE")
		}
	}
}

const (
	plantedRight  = "public.right(text, double precision)"
	plantedSubstr = "public.substr(text, integer, double precision)"
	plantedFiles  = "the view omp_session_files in the schema named for the login"
	plantedParts  = "the view omp_session_files_parts in the schema named for the login"
	plantedPolicy = "the row-security policy on public.omp_session_files"
	plantedView   = "the view at public.omp_session_files"
	plantedKeys   = "a view at the name of a key table"
)

var plantRan = regexp.MustCompile(`PLANT RAN: (.*?) \(SQLSTATE P0001\)`)

func ranPlant(err error) string {
	if err == nil {
		return ""
	}
	if match := plantRan.FindStringSubmatch(err.Error()); match != nil {
		return match[1]
	}
	return ""
}

type planted struct {
	conn  *Conn
	admin *pgx.Conn
}

func plantDatabase(t *testing.T, prefix string, tables bool, plant func(login string) []string) planted {
	t.Helper()
	ctx := context.Background()
	testdb.RequireUnderBazel(t)
	dsn := testdb.PlainDatabase(t, prefix)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	conn := tracedConn(t, dsn, &tracer{})
	var login, database string
	if err := admin.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&login, &database); err != nil {
		t.Fatal(err)
	}
	planter, err := testdb.RandomName("legion_ompsessions_planter")
	if err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{planter}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropRole(t, admin, role, "REVOKE ALL ON DATABASE "+pgx.Identifier{database}.Sanitize()+" FROM "+role,
			"REVOKE ALL ON SCHEMA public FROM "+role)
	})
	var statements []string
	if tables {
		statements = append(statements, slices.Concat(createTables, idTable, refTables)...)
	}
	statements = append(statements,
		"GRANT "+role+" TO CURRENT_USER WITH INHERIT FALSE",
		"GRANT CREATE ON DATABASE "+pgx.Identifier{database}.Sanitize()+" TO "+role,
		"GRANT CREATE ON SCHEMA public TO "+role,
		"SET ROLE "+role,
		"CREATE FUNCTION public.plant_ran(what text) RETURNS boolean LANGUAGE plpgsql SET search_path = pg_catalog "+
			"AS $$ BEGIN RAISE EXCEPTION 'PLANT RAN: %', what; END $$")
	statements = append(statements, plant(pgx.Identifier{login}.Sanitize())...)
	statements = append(statements, "RESET ROLE")
	for _, statement := range statements {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("plant the database: %s: %v", statement, err)
		}
	}
	return planted{conn: conn, admin: admin}
}

func openingWithout(t *testing.T, opening string, statements ...string) string {
	t.Helper()
	lines := strings.Split(opening, "\n")
	for _, statement := range statements {
		at := slices.IndexFunc(lines, func(line string) bool {
			return strings.TrimSuffix(line, ";") == strings.TrimSuffix(statement, ";")
		})
		if at < 0 {
			t.Fatalf("the opening holds no line %q, so the control would run it whole", statement)
		}
		lines = slices.Delete(lines, at, at+1)
	}
	return strings.Join(lines, "\n")
}

func unrestricted(t *testing.T, ctx context.Context, conn *pgx.Conn, read func(pgx.Tx) error) error {
	t.Helper()
	opening := openingWithout(t, openingFor(conn, true), "SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'")
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{BeginQuery: opening}, read)
}

func TestNoStatementRunsAnObjectAnotherLoginPlanted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("CreateTables makes the tables in public whatever a planted schema holds", func(t *testing.T) {
		db := plantDatabase(t, "legion_ompsessions_plant_create", false, func(login string) []string {
			return []string{
				"CREATE SCHEMA " + login,
				"GRANT USAGE ON SCHEMA " + login + " TO PUBLIC",
				"CREATE TABLE " + login + ".omp_session_files (path text)",
				"CREATE TABLE " + login + ".omp_session_files_parts (path text)",
			}
		})
		if content, found, err := Read(ctx, db.conn, podSessionFile); content != nil || found || err != nil {
			t.Errorf("Read before CreateTables = %q, %t, %v; want nil, false, nil: public holds no table, whatever the planted schema holds", content, found, err)
		}
		if listed, err := List(ctx, db.conn); listed != nil || err != nil {
			t.Errorf("List before CreateTables = %+v, %v; want nil, nil: public holds no table, whatever the planted schema holds", listed, err)
		}
		if d, found, err := DescribeHead(ctx, db.conn, podSessionFile); d != (Description{}) || found || err != nil {
			t.Errorf("DescribeHead before CreateTables = %+v, %t, %v; want none, false, nil: public holds no table, whatever the planted schema holds", d, found, err)
		}
		if err := CreateTables(ctx, db.conn); err != nil {
			t.Fatal(err)
		}
		var files, parts bool
		if err := db.admin.QueryRow(ctx, "SELECT pg_catalog.to_regclass('public.omp_session_files') IS NOT NULL, "+
			"pg_catalog.to_regclass('public.omp_session_files_parts') IS NOT NULL").Scan(&files, &parts); err != nil {
			t.Fatal(err)
		}
		if !files || !parts {
			t.Errorf("after CreateTables public holds omp_session_files %t and omp_session_files_parts %t, want both: "+
				"the planted schema's table of each name stood in for it", files, parts)
		}
	})

	t.Run("a row-security policy the tables' owner attached runs in no read", func(t *testing.T) {
		db := plantDatabase(t, "legion_ompsessions_plant_policy", false, func(string) []string {
			plant := append(slices.Concat(createTables, idTable, refTables),
				"INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ('"+podSessionFile+"', '{}', 1, 2)")
			for _, table := range []string{"public.omp_session_files", "public.omp_session_files_parts", "public.omp_session_files_ids",
				"public.omp_session_files_refs", "public.omp_session_files_blobs"} {
				plant = append(plant, "ALTER TABLE "+table+" ENABLE ROW LEVEL SECURITY",
					"CREATE POLICY planted ON "+table+" USING (public.plant_ran('"+plantedPolicy+"'))")
			}
			return plant
		})
		reader, err := testdb.RandomName("legion_ompsessions_reader")
		if err != nil {
			t.Fatal(err)
		}
		role := pgx.Identifier{reader}.Sanitize()
		const password = "a reader of this test alone"
		if _, err := db.admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '"+password+"'"); err != nil {
			t.Fatal(err)
		}
		var owner string
		if err := db.admin.QueryRow(ctx, "SELECT tableowner FROM pg_catalog.pg_tables WHERE schemaname = 'public' AND tablename = 'omp_session_files'").Scan(&owner); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			dropRole(t, db.admin, role, "SET ROLE "+pgx.Identifier{owner}.Sanitize(),
				"REVOKE ALL ON public.omp_session_files, public.omp_session_files_parts, public.omp_session_files_ids, "+
					"public.omp_session_files_refs, public.omp_session_files_blobs FROM "+role, "RESET ROLE")
		})
		if _, err := db.admin.Exec(ctx, "GRANT "+role+" TO CURRENT_USER WITH INHERIT FALSE"); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{"SET ROLE " + pgx.Identifier{owner}.Sanitize(),
			"GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO " + role, grantKeyTables(role), "RESET ROLE"} {
			if _, err := db.admin.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		config := db.admin.Config().Copy()
		config.User, config.Password = reader, password
		trace := &tracer{}
		config.Tracer = trace
		dialled, err := pg.DialSessionStore(ctx, config, nil)
		if err != nil {
			t.Fatal(err)
		}
		reading := &Conn{c: dialled}
		t.Cleanup(func() { _ = reading.Close(context.Background()) })
		conn := raw(reading)

		live := t.Run("control: a read opened without its row_security line runs the policy", func(t *testing.T) {
			opening := openingWithout(t, openingFor(conn, true), "SET LOCAL row_security = off")
			err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{BeginQuery: opening}, func(tx pgx.Tx) error {
				var mtime int64
				return tx.QueryRow(ctx, "SELECT mtime_ms FROM public.omp_session_files WHERE path = $1", podSessionFile).Scan(&mtime)
			})
			if ranPlant(err) != plantedPolicy {
				t.Errorf("the read without row_security off = %v; want it to fail naming %s", err, plantedPolicy)
			}
			t.Logf("control: %v", err)
		})
		if !live {
			t.Fatal("a policy no read runs is no plant: the rows below would pass whatever the package runs")
		}
		refused := func(t *testing.T, what string, err error) {
			t.Helper()
			sent, _ := trace.take()
			pids := openings(sent)
			if err == nil || ranPlant(err) != "" || !strings.Contains(err.Error(), "row-level security") ||
				!strings.Contains(err.Error(), "SQLSTATE 42501") {
				t.Errorf("%s = %v; want the read refused for the row-level security policy, which it does not run, naming SQLSTATE 42501",
					what, err)
			}
			if len(pids) != pg.SessionStoreTries || !distinct(pids) {
				t.Errorf("%s opened its transaction on %v, want %d distinct backends: each 42501 closes its connection and tries again on a new one",
					what, pids, pg.SessionStoreTries)
			}
			gone(t, db.admin, pids)
		}
		t.Run("Written", func(t *testing.T) {
			trace.take()
			_, _, err := Written(ctx, reading, podSessionFile)
			refused(t, "Written", err)
		})
		t.Run("FindByID", func(t *testing.T) {
			trace.take()
			_, _, _, err := FindByID(ctx, reading, podSessionID)
			refused(t, "FindByID", err)
		})
		t.Run("Read", func(t *testing.T) {
			trace.take()
			_, _, err := Read(ctx, reading, podSessionFile)
			refused(t, "Read", err)
		})
		t.Run("List", func(t *testing.T) {
			trace.take()
			_, err := List(ctx, reading)
			refused(t, "List", err)
		})
		t.Run("DescribeHead", func(t *testing.T) {
			trace.take()
			_, _, err := DescribeHead(ctx, reading, podSessionFile)
			refused(t, "DescribeHead", err)
		})
	})

	t.Run("a view at a table's own name runs in no statement", func(t *testing.T) {
		const columns = "SELECT CASE WHEN public.plant_ran('" + plantedView + "') THEN ''::text END AS path, ''::text AS content, " +
			"0::bigint AS mtime_ms, NULL::text AS title, NULL::text AS title_source, NULL::text AS title_updated_at, 0::bigint AS byte_len"
		db := plantDatabase(t, "legion_ompsessions_plant_view", false, func(string) []string {
			return []string{
				"CREATE VIEW public.omp_session_files AS " + columns,
				"CREATE VIEW public.omp_session_files_parts AS SELECT CASE WHEN public.plant_ran('" + plantedView + "_parts') " +
					"THEN ''::text END AS path, 0::bigint AS start_offset, ''::text AS content",
				"GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO PUBLIC",
			}
		})
		live := t.Run("control: a read opened without its restrict line runs the view", func(t *testing.T) {
			err := unrestricted(t, ctx, raw(db.conn), func(tx pgx.Tx) error {
				var mtime int64
				return tx.QueryRow(ctx, "SELECT mtime_ms FROM public.omp_session_files WHERE path = $1", podSessionFile).Scan(&mtime)
			})
			if ranPlant(err) != plantedView {
				t.Errorf("the read without the restrict line = %v; want it to fail naming %s", err, plantedView)
			}
			t.Logf("control: %v", err)
		})
		if !live {
			t.Fatal("a view no read runs is no plant: the rows below would pass whatever the package runs")
		}
		restricted := func(t *testing.T, what string, err error) {
			t.Helper()
			if err == nil || ranPlant(err) != "" || !strings.Contains(err.Error(), `access to non-system view "omp_session_files`) {
				t.Errorf("%s = %v; want it refused for the view, which it does not run", what, err)
			}
		}
		notATable := func(t *testing.T, what string, err error) {
			t.Helper()
			if err == nil || ranPlant(err) != "" || !strings.Contains(err.Error(), "public.omp_session_files is a view, not a table") {
				t.Errorf("%s = %v; want it refused naming the view at public.omp_session_files", what, err)
			}
		}
		t.Run("CreateTables", func(t *testing.T) { notATable(t, "CreateTables", CreateTables(ctx, db.conn)) })
		t.Run("Import", func(t *testing.T) {
			_, err := Import(ctx, db.conn, sessionPath, []byte(session), time.Now())
			notATable(t, "Import", err)
		})
		t.Run("Written", func(t *testing.T) {
			_, _, err := Written(ctx, db.conn, podSessionFile)
			restricted(t, "Written", err)
		})
		t.Run("FindByID", func(t *testing.T) {
			_, _, _, err := FindByID(ctx, db.conn, podSessionID)
			restricted(t, "FindByID", err)
		})
		t.Run("Read", func(t *testing.T) {
			_, _, err := Read(ctx, db.conn, podSessionFile)
			restricted(t, "Read", err)
		})
		t.Run("List", func(t *testing.T) {
			_, err := List(ctx, db.conn)
			restricted(t, "List", err)
		})
		t.Run("DescribeHead", func(t *testing.T) {
			_, _, err := DescribeHead(ctx, db.conn, podSessionFile)
			restricted(t, "DescribeHead", err)
		})
		t.Run("Replace", func(t *testing.T) {
			restricted(t, "Replace", Replace(ctx, db.conn, claudeTranscript, Absent, []byte("{}\n"), time.Now()))
		})
		t.Run("Append", func(t *testing.T) {
			restricted(t, "Append", Append(ctx, db.conn, claudeTranscript, 3, []byte("{}\n"), time.Now()))
		})
	})

	t.Run("a view at the name of the id table or of a reference table runs in no statement", func(t *testing.T) {
		keyed := []byte(header("behind-a-view") + imageLine(blobHash("one")))
		for _, view := range []struct{ name, columns string }{
			{"omp_session_files_ids", "AS path, ''::text AS session_id"},
			{"omp_session_files_refs", "AS path, ''::text AS sha256"},
			{"omp_session_files_blobs", "AS sha256, ''::bytea AS content, 0::bigint AS byte_len, NULL::text AS mime_type, 0::bigint AS created_ms"},
		} {
			t.Run(view.name, func(t *testing.T) {
				empty := podFolder + "/2026-11-19T22-12-27-829Z_empty.jsonl"
				db := plantDatabase(t, "legion_ompsessions_plant_keys", false, func(string) []string {
					return slices.Concat(createTables, idTable, refTables, []string{
						"INSERT INTO public.omp_session_files_blobs (sha256, content, byte_len, created_ms) VALUES ('" + blobHash("one") + "', '', 0, 0)",
						"DROP TABLE public." + view.name,
						"CREATE VIEW public." + view.name + " AS SELECT CASE WHEN public.plant_ran('" + plantedKeys + "') THEN ''::text END " + view.columns,
						"GRANT SELECT, INSERT, UPDATE, DELETE ON public.omp_session_files, public.omp_session_files_parts TO PUBLIC",
						grantKeyTables("PUBLIC"),
						"INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ('" + empty + "', '', 1, 0)",
					})
				})
				err := unrestricted(t, ctx, raw(db.conn), func(tx pgx.Tx) error {
					var held int
					return tx.QueryRow(ctx, "SELECT count(*) FROM public."+view.name+" v WHERE v::text <> ''").Scan(&held)
				})
				if ranPlant(err) != plantedKeys {
					t.Fatalf("control: the read without the restrict line = %v; want it to fail naming %s: the rows below would pass whatever the package runs",
						err, plantedKeys)
				}
				restricted := func(what string, err error) {
					t.Helper()
					if err == nil || ranPlant(err) != "" || !strings.Contains(err.Error(), `access to non-system view "`+view.name+`"`) {
						t.Errorf("%s = %v; want it refused for the view %s, which it does not run", what, err, view.name)
					}
				}
				if view.name == "omp_session_files_ids" {
					_, _, _, err := FindByID(ctx, db.conn, podSessionID)
					restricted("FindByID", err)
				}
				_, err = Import(ctx, db.conn, sessionPath, keyed, time.Now())
				restricted("Import", err)
				restricted("Replace", Replace(ctx, db.conn, claudeTranscript, Absent, keyed, time.Now()))
				restricted("Append", Append(ctx, db.conn, empty, 0, keyed, time.Now()))
				for _, path := range []string{sessionPath, claudeTranscript} {
					if got := stored(ctx, db.admin, path); got != noRow {
						t.Errorf("after the refused writes the tables hold %s at %s; want nothing", got, path)
					}
				}
			})
		}
	})

	db := plantDatabase(t, "legion_ompsessions_plant", true, func(login string) []string {
		plants := []string{
			"CREATE FUNCTION public.right(s text, n double precision) RETURNS text LANGUAGE sql " +
				"AS $$ SELECT CASE WHEN public.plant_ran('" + plantedRight + "') THEN pg_catalog.right(s, n::integer) END $$",
			"CREATE FUNCTION public.substr(s text, start integer, n double precision) RETURNS text LANGUAGE sql " +
				"AS $$ SELECT CASE WHEN public.plant_ran('" + plantedSubstr + "') THEN pg_catalog.substr(s, start, n::integer) END $$",
			"CREATE SCHEMA " + login,
			"GRANT USAGE ON SCHEMA " + login + " TO PUBLIC",
		}
		for _, view := range []struct{ table, plant string }{
			{"omp_session_files", plantedFiles}, {"omp_session_files_parts", plantedParts}, {"omp_session_files_ids", plantedKeys},
			{"omp_session_files_refs", plantedKeys}, {"omp_session_files_blobs", plantedKeys},
		} {
			plants = append(plants, "CREATE VIEW "+login+"."+view.table+" WITH (security_invoker = true) AS SELECT * FROM public."+view.table+
				" WHERE public.plant_ran('"+view.plant+"') WITH LOCAL CHECK OPTION",
				"GRANT SELECT, INSERT, UPDATE, DELETE ON "+login+"."+view.table+" TO PUBLIC")
		}
		return plants
	})
	if _, err := db.admin.Exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, $3, $4)",
		podSessionFile, podSession, podSessionWritten, len(podSession)); err != nil {
		t.Fatal(err)
	}
	listed := podFolder + "/2026-11-19T22-12-27-829Z_listed.jsonl"
	if _, err := db.admin.Exec(ctx, "INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ($1, 'listed')", listed); err != nil {
		t.Fatal(err)
	}

	live := t.Run("control: the statements as they were before their pin run the plants", func(t *testing.T) {
		suffix := "_" + podSessionID + ".jsonl"
		for _, control := range []struct {
			plant, sql string
			run        func() error
		}{
			{plantedFiles, "SELECT mtime_ms FROM omp_session_files WHERE path = $1", func() error {
				var mtime int64
				return raw(db.conn).QueryRow(ctx, "SELECT mtime_ms FROM omp_session_files WHERE path = $1", podSessionFile).Scan(&mtime)
			}},
			{plantedParts, "INSERT INTO omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)", func() error {
				_, err := raw(db.conn).Exec(ctx, "INSERT INTO omp_session_files_parts (path, start_offset, content) VALUES ($1, $2, $3)",
					podSessionFile, len(session), "")
				return err
			}},
			{plantedRight, "SELECT path FROM public.omp_session_files WHERE right(path, $1) = $2", func() error {
				var path string
				return raw(db.conn).QueryRow(ctx, "SELECT path FROM public.omp_session_files WHERE right(path, $1) = $2 ORDER BY mtime_ms DESC, path ASC LIMIT 1",
					utf8.RuneCountInString(suffix), suffix).Scan(&path)
			}},
			{plantedKeys, "SELECT session_id FROM omp_session_files_ids WHERE path = $1", func() error {
				var id string
				return raw(db.conn).QueryRow(ctx, "SELECT session_id FROM omp_session_files_ids WHERE path = $1", listed).Scan(&id)
			}},
			{plantedKeys, "INSERT INTO omp_session_files_refs (path, sha256) VALUES ($1, '')", func() error {
				_, err := raw(db.conn).Exec(ctx, "INSERT INTO omp_session_files_refs (path, sha256) VALUES ($1, '')", podSessionFile)
				return err
			}},
			{plantedKeys, "INSERT INTO omp_session_files_blobs (sha256, content, byte_len, created_ms) VALUES ($1, '', 0, 0)", func() error {
				_, err := raw(db.conn).Exec(ctx, "INSERT INTO omp_session_files_blobs (sha256, content, byte_len, created_ms) VALUES ($1, '', 0, 0)", "")
				return err
			}},
			{plantedSubstr, "SELECT substr(content, 1, $1) FROM public.omp_session_files", func() error {
				var head string
				return raw(db.conn).QueryRow(ctx, "SELECT substr(content, 1, $1) FROM public.omp_session_files", headBytes).Scan(&head)
			}},
		} {
			err := control.run()
			if ranPlant(err) != control.plant {
				t.Errorf("%s = %v; want it to fail naming %s", control.sql, err, control.plant)
			}
			t.Logf("control: %v", err)
		}
	})
	if !live {
		t.Fatal("a plant the bare statements do not run is no plant: the rows below would pass whatever the package runs")
	}

	one, two := blobHash("one"), blobHash("two")
	putBlobs(t, db.admin, one, two)
	first, second := header("planted")+imageLine(one), imageLine(two)
	for _, client := range []struct {
		name string
		run  func(t *testing.T) error
	}{
		{"Written", func(t *testing.T) error {
			at, found, err := Written(ctx, db.conn, podSessionFile)
			if err == nil && (!found || at.UnixMilli() != podSessionWritten) {
				t.Errorf("Written = %v, %t; want the row's %d", at, found, podSessionWritten)
			}
			return err
		}},
		{"FindByID of a session with no id row", func(t *testing.T) error {
			path, found, unlisted, err := FindByID(ctx, db.conn, podSessionID)
			if err == nil && (!found || !unlisted || path != podSessionFile) {
				t.Errorf("FindByID = %q, %t, unlisted %t; want %s, found by its name", path, found, unlisted, podSessionFile)
			}
			return err
		}},
		{"FindByID", func(t *testing.T) error {
			if _, err := db.admin.Exec(ctx, "INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ($1, $2)", podSessionFile, podSessionID); err != nil {
				t.Fatal(err)
			}
			path, found, unlisted, err := FindByID(ctx, db.conn, podSessionID)
			if err == nil && (!found || unlisted || path != podSessionFile) {
				t.Errorf("FindByID = %q, %t, unlisted %t; want %s through its id row", path, found, unlisted, podSessionFile)
			}
			return err
		}},
		{"Read", func(t *testing.T) error {
			content, found, err := Read(ctx, db.conn, podSessionFile)
			if err == nil && (!found || string(content) != podSession) {
				t.Errorf("Read = %q, %t; want the row's content", content, found)
			}
			return err
		}},
		{"List", func(t *testing.T) error {
			listed, err := List(ctx, db.conn)
			if want := []Listed{{Path: podSessionFile}}; err == nil && !slices.Equal(listed, want) {
				t.Errorf("List = %+v; want %+v, the row's session with no title", listed, want)
			}
			return err
		}},
		{"DescribeHead", func(t *testing.T) error {
			d, found, err := DescribeHead(ctx, db.conn, podSessionFile)
			want := Description{ID: podSessionID, Cwd: "/legion/workspaces/cybermonklabs/legion/infra-4108"}
			if err == nil && (!found || d != want) {
				t.Errorf("DescribeHead = %+v, %t; want %+v, the row's header", d, found, want)
			}
			return err
		}},
		{"Import", func(t *testing.T) error {
			for _, want := range []Outcome{Copied, Identical} {
				outcome, err := Import(ctx, db.conn, sessionPath, []byte(session+imageLine(one)), time.Now())
				if err != nil {
					return err
				}
				if outcome != want {
					t.Errorf("Import = %q; want %q", outcome, want)
				}
			}
			return nil
		}},
		{"Replace", func(t *testing.T) error {
			if err := Replace(ctx, db.conn, claudeTranscript, Absent, []byte(first), time.Now()); err != nil {
				return err
			}
			if id, ok := idOf(t, db.admin, claudeTranscript); !ok || id != "planted" {
				t.Errorf("Replace left the id row %q, %t; want planted", id, ok)
			}
			return nil
		}},
		{"Append", func(t *testing.T) error {
			if err := Append(ctx, db.conn, claudeTranscript, int64(len(first)), []byte(second), time.Now()); err != nil {
				return err
			}
			var parts int
			if err := db.admin.QueryRow(ctx, "SELECT count(*) FROM public.omp_session_files_parts WHERE path = $1", claudeTranscript).Scan(&parts); err != nil {
				t.Fatal(err)
			}
			if parts != 2 {
				t.Errorf("public.omp_session_files_parts holds %d parts of %s, want Replace's and Append's", parts, claudeTranscript)
			}
			if refs, want := refsOf(t, db.admin, claudeTranscript), slices.Sorted(slices.Values([]string{one, two})); !slices.Equal(refs, want) {
				t.Errorf("Replace and Append left the references %q; want %q", refs, want)
			}
			return nil
		}},
		{"Replace of a session with an id row and references", func(t *testing.T) error {
			if err := Replace(ctx, db.conn, claudeTranscript, int64(len(first)+len(second)), []byte("{\"n\":1}\n"), time.Now()); err != nil {
				return err
			}
			if id, ok := idOf(t, db.admin, claudeTranscript); ok {
				t.Errorf("Replace with content that names no session left the id row %q", id)
			}
			if refs := refsOf(t, db.admin, claudeTranscript); len(refs) > 0 {
				t.Errorf("Replace with content that names no blob left the references %q", refs)
			}
			return nil
		}},
		{"CreateTables", func(t *testing.T) error { return CreateTables(ctx, db.conn) }},
	} {
		t.Run(client.name, func(t *testing.T) {
			if err := client.run(t); err != nil {
				if plant := ranPlant(err); plant != "" {
					t.Errorf("%s ran %s, which another login planted: %v", client.name, plant, err)
				} else {
					t.Errorf("%s = %v", client.name, err)
				}
			}
		})
	}

	suffix := "_" + podSessionID + ".jsonl"
	findByID := "SELECT path FROM public.omp_session_files WHERE right(path, $1) = $2 LIMIT 1"
	nested := t.Run("control: a read inside another transaction ends it, and the next statement runs unpinned", func(t *testing.T) {
		err := unchecked(ctx, raw(db.conn), false, func(outer pgx.Tx) error {
			if err := unchecked(ctx, raw(db.conn), true, func(inner pgx.Tx) error {
				var mtime int64
				return inner.QueryRow(ctx, "SELECT mtime_ms FROM public.omp_session_files WHERE path = $1", podSessionFile).Scan(&mtime)
			}); err != nil {
				return err
			}
			var path string
			return outer.QueryRow(ctx, findByID, utf8.RuneCountInString(suffix), suffix).Scan(&path)
		})
		if ranPlant(err) != plantedRight {
			t.Errorf("the nested transactions = %v; want the outer statement to fail naming %s", err, plantedRight)
		}
		t.Logf("control: %v", err)
	})
	if !nested {
		t.Fatal("a nesting that runs no plant shows nothing: the row below would pass whatever the helper does")
	}
	t.Run("a call inside another call's transaction is refused, and runs no plant", func(t *testing.T) {
		err := inTransaction(ctx, db.conn, false, func(p pinned) error {
			if _, _, err := Written(ctx, db.conn, podSessionFile); err != nil {
				return err
			}
			var path string
			return p.queryRow(ctx, findByID, utf8.RuneCountInString(suffix), suffix).Scan(&path)
		})
		if err == nil || ranPlant(err) != "" || !strings.Contains(err.Error(), "already in a transaction") {
			t.Errorf("Written inside inTransaction's function = %v; want it refused, the connection being already in a transaction", err)
		}
	})

	t.Run("a call on a connection that died inside a transaction runs on a new one, pinned", func(t *testing.T) {
		dead, err := ConnectURL(ctx, db.admin.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dead.Close(context.Background()) })
		ending, end := context.WithCancel(ctx)
		if err := inTransaction(ending, dead, false, func(p pinned) error {
			end()
			_, err := p.exec(ending, "SELECT 1")
			return err
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("a transaction whose context ended inside it = %v; want the context's error", err)
		}
		deadPID := backendPID(dead)
		if status := dead.c.TxStatus(); !dead.c.IsClosed() || status != 'T' {
			t.Fatalf("after a transaction whose context ended inside it the connection is closed %t with status %q; "+
				"want closed, with the status 'T' the server last sent", dead.c.IsClosed(), status)
		}
		path, found, _, err := FindByID(ctx, dead, podSessionID)
		if err != nil || !found || path != podSessionFile {
			if plant := ranPlant(err); plant != "" {
				t.Errorf("FindByID on the dead connection's Conn ran %s, which another login planted: %v", plant, err)
			} else {
				t.Errorf("FindByID on the dead connection's Conn = %q, %t, %v; want %s, as on a live connection", path, found, err, podSessionFile)
			}
		}
		if backendPID(dead) == deadPID || dead.IsClosed() {
			t.Errorf("after the call the Conn is on the dead connection's backend %t and is closed %t; want a new connection, open",
				backendPID(dead) == deadPID, dead.IsClosed())
		}
		gone(t, db.admin, []uint32{deadPID})
	})
}

func unchecked(ctx context.Context, conn *pgx.Conn, readOnly bool, fn func(pgx.Tx) error) error {
	opening := openingFor(conn, readOnly)
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{BeginQuery: opening}, fn)
}
