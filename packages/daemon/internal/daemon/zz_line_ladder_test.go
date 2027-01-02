package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	linePrograms      = "dispatch-programs.tar.gz"
	lineLaddersAtOnce = 6
	lineStageWorks    = 5 * time.Minute
)

var lineProgramsSHA256 = flag.String("line.programs", "", "the SHA-256 of the archive of the released Dispatch programs that bring the old release's Dispatch databases to this tree's")

type dispatchStage struct {
	release, program string
	work             string
}

// dispatchStages are the releases that the guide Running Dispatch names for a database of a release before v79.6.0 whose
// older fills are done, each with the SHA-256 of its program and with the query that answers 0 once its servers did their work.
var dispatchStages = []dispatchStage{
	{release: "79.6.0", program: "41fa8c4c0312fe55868e5d31dca73fc84d7a5db75ea0cb5bbada734ccf93c3b8", work: `
		select (select count(*) from artifact_reviews where content_sha256 is null and artifact_version_text_sha256(artifact_id, version) is not null)
		 + (select count(*) from check_states where event_seq = 0) + (select count(*) from check_state_sets where event_seq = 0)
		 + (select count(*) from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		    where f.task_run_starts is null and (v.markdown is not null or f.text_form is not null)
		    and (not exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)
		      or v.artifact_id not in (select artifact_id from artifact_retirements union select artifact_id from artifact_deletions where deleted_at is not null)
		      and not exists (select from artifact_versions n where n.artifact_id = v.artifact_id and n.number > v.number)))
		 + case when exists (select from release_pass_receipts where pass = 'search-names-split-at-slash') then 0 else 1 end`},
	{release: "91.0.0", program: "aec01d5365ab71197c1e84344d109103fe5d8e2f5bf7d3ec9713e61bc6b9e84d", work: `
		select (case when exists (select from search_upkeep_state where activated_at is not null) then 0 else 1 end)
		 + (case when exists (select from event_delivery_rollout where seeded) then 0 else 1 end)
		 + (select count(*) from index_build_declarations d where d.version > 0 and not exists (
		      select from pg_index i join pg_class c on c.oid = i.indexrelid
		       where i.indrelid = to_regclass(format('%I.%I', d.schema, d.table_name)) and c.relname = d.index_name
		         and i.indisvalid and i.indisready and i.indislive and (i.indisunique or not d.unique_build)))`},
	{release: "102.0.0", program: "881676b0ad17d1ea2fd624b921bd82ff9333d31afe25d214fb04628a8deb2299"},
}

const olderFills = `
	select (select count(*) from session_titles_backfill) + (select count(*) from issue_sessions_fill)
	 + case when exists (select from document_search_backfill where done) then 0 else 1 end
	 + case when exists (select from embeddings_project_key_backfill where done) then 0 else 1 end
	 + case when exists (select from search_items_fill where done) then 0 else 1 end
	 + case when exists (select from issue_resolved_fill where done) then 0 else 1 end
	 + case when exists (select from priority_members_fill where done) then 0 else 1 end
	 + case when exists (select from priority_members_fields_fill where done) then 0 else 1 end
	 + case when exists (select from priority_members_order_fill where done) then 0 else 1 end
	 + case when exists (select from search_coverage_filled) then 0 else 1 end`

// dispatchFacts are the Dispatch tables whose rows name the steps, the sessions, the outcomes and the commits of a line.
var dispatchFacts = []string{"events", "handoffs", "issues", "artifacts", "artifact_versions", "artifact_reviews", "issue_sessions", "issue_role_holders", "issue_role_session_holders"}

func makeDispatchRoles(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{
		`do $$ declare r text; begin foreach r in array array['dispatch_reader nologin', 'dispatch_app nologin nobypassrls noinherit', 'dispatch_open nologin nobypassrls noinherit', 'dispatch_row_limited nologin'] loop
			if to_regrole(split_part(r, ' ', 1)) is null then execute 'create role ' || r; end if; end loop; end $$`,
		`grant dispatch_app, dispatch_open to current_user with set true, inherit false`,
	} {
		if _, err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func unpackDispatchPrograms(t *testing.T, archive, into string) {
	t.Helper()
	if *lineProgramsSHA256 == "" {
		t.Fatal("-line.programs is missing: the test takes no archive whose sum it is not told")
	}
	text, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("the test does not see its Dispatch programs: %v", err)
	}
	sum := sha256.Sum256(text)
	if got := hex.EncodeToString(sum[:]); got != *lineProgramsSHA256 {
		t.Fatalf("the archive %s has the sum %s, want %s", archive, got, *lineProgramsSHA256)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	for members := tar.NewReader(unzipped); ; {
		member, err := members.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if member.Typeflag != tar.TypeReg {
			continue
		}
		if !filepath.IsLocal(member.Name) {
			t.Fatalf("the archive holds the path %s", member.Name)
		}
		file := filepath.Join(into, member.Name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(members)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, stage := range dispatchStages {
		if got, _ := sumOfFile(t, filepath.Join(into, stage.release, "envoy-dispatch")); got != stage.program {
			t.Fatalf("the Dispatch program of %s has the sum %s, want %s", stage.release, got, stage.program)
		}
		fmt.Printf("=== INPUT %s the program of Dispatch %s\n", stage.program, stage.release)
	}
}

func sumOfFile(t *testing.T, file string) (string, int64) {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), int64(len(text))
}

type dispatchRow struct {
	text    string
	columns map[string]any
}

func dispatchRows(ctx context.Context, conn *pgx.Conn) (map[string][]dispatchRow, error) {
	held := map[string][]dispatchRow{}
	for _, table := range dispatchFacts {
		rows, err := conn.Query(ctx, `select to_jsonb(x)::text from `+table+` x`)
		if err != nil {
			return nil, err
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", table, err)
		}
		for _, text := range texts {
			row := dispatchRow{text: text}
			if err := json.Unmarshal([]byte(text), &row.columns); err != nil {
				return nil, err
			}
			held[table] = append(held[table], row)
		}
	}
	return held, nil
}

// dispatchChanges prints what one step of a release changed in the rows of dispatchFacts, each row against the one that
// differs from it in the fewest of the columns that both have, and answers the tables that hold fewer rows than before.
func dispatchChanges(store, step string, before, after map[string][]dispatchRow) []string {
	var lost []string
	for _, table := range dispatchFacts {
		changed := 0
		for _, row := range before[table] {
			var closest []string
			fewest := -1
			for _, now := range after[table] {
				var differs []string
				for column, value := range row.columns {
					if current, held := now.columns[column]; held && !reflect.DeepEqual(current, value) {
						differs = append(differs, fmt.Sprintf("%s: %.120v, now %.120v", column, value, current))
					}
				}
				if fewest < 0 || len(differs) < fewest {
					closest, fewest = differs, len(differs)
				}
			}
			if fewest != 0 {
				changed++
				slices.Sort(closest)
				fmt.Printf("=== LADDER %s CHANGED by %s in %s: the row %.160s: %q\n", store, step, table, row.text, closest)
			}
		}
		var gone []string
		if len(before[table]) > 0 && len(after[table]) > 0 {
			for column := range before[table][0].columns {
				if _, held := after[table][0].columns[column]; !held {
					gone = append(gone, column)
				}
			}
		}
		slices.Sort(gone)
		if changed > 0 || len(gone) > 0 || len(after[table]) != len(before[table]) {
			fmt.Printf("=== LADDER %s by %s, %s: %d rows before, %d after, %d changed, columns gone %q\n", store, step, table, len(before[table]), len(after[table]), changed, gone)
		}
		if len(after[table]) < len(before[table]) {
			lost = append(lost, table)
		}
	}
	return lost
}

// climbDispatch runs the released programs in their order on one restored Dispatch database. It prints what each of their
// steps changed in the rows of dispatchFacts, and refuses a database that lost one of those rows.
func climbDispatch(ctx context.Context, programs, home, store, dsn string, log io.Writer) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var owed int
	if err := conn.QueryRow(ctx, olderFills).Scan(&owed); err != nil || owed != 0 {
		return fmt.Errorf("the database owes %d of the fills of older releases: %w", owed, err)
	}
	held, err := dispatchRows(ctx, conn)
	if err != nil {
		return err
	}
	var lost []string
	compare := func(step string) error {
		now, err := dispatchRows(ctx, conn)
		if err != nil {
			return err
		}
		for _, table := range dispatchChanges(store, step, held, now) {
			lost = append(lost, table+" by "+step)
		}
		held = now
		return nil
	}
	for _, stage := range dispatchStages {
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		address := free.Addr().String()
		if err := free.Close(); err != nil {
			return err
		}
		_, port, _ := strings.Cut(address, ":")
		run := func(arguments ...string) *exec.Cmd {
			command := exec.Command(filepath.Join(programs, stage.release, "envoy-dispatch"), arguments...)
			command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "DATABASE_URL=" + dsn, "DISPATCH_NATS_DISABLED=1", "DISPATCH_AGENT_TOKEN=ladder",
				"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1", "DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + port,
				"DISPATCH_SERVER_URL=http://" + address, "DISPATCH_WEB_DIST=" + filepath.Join(programs, stage.release, "dispatch-web")}
			command.Stdout, command.Stderr = log, log
			return command
		}
		began := time.Now()
		fmt.Fprintf(log, "LADDER %s migrate of %s\n", store, stage.release)
		if err := run("migrate").Run(); err != nil {
			return fmt.Errorf("the migrate of %s: %w", stage.release, err)
		}
		took, served := time.Since(began).Round(time.Second), time.Duration(0)
		if err := compare("the migrate of " + stage.release); err != nil {
			return err
		}
		if stage.work != "" {
			began = time.Now()
			fmt.Fprintf(log, "LADDER %s serve of %s\n", store, stage.release)
			server := run()
			if err := server.Start(); err != nil {
				return err
			}
			ended := make(chan error, 1)
			go func() { ended <- server.Wait() }()
			left := -1
			for left != 0 && time.Since(began) < lineStageWorks && len(ended) == 0 {
				time.Sleep(500 * time.Millisecond)
				if err := conn.QueryRow(ctx, stage.work).Scan(&left); err != nil {
					left = -1
					fmt.Fprintf(log, "LADDER %s the work query of %s: %v\n", store, stage.release, err)
				}
			}
			served = time.Since(began).Round(time.Second)
			_ = server.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-ended:
				fmt.Fprintf(log, "LADDER %s the server of %s ended: %v\n", store, stage.release, err)
			case <-time.After(time.Minute):
				_ = server.Process.Kill()
				<-ended
			}
			if left != 0 {
				return fmt.Errorf("the servers of %s left %d pieces of their work after %s", stage.release, left, served)
			}
			if err := compare("the servers of " + stage.release); err != nil {
				return err
			}
		}
		var versions, newest int64
		if err := conn.QueryRow(ctx, `select count(*), max(version) from schema_migrations`).Scan(&versions, &newest); err != nil {
			return err
		}
		fmt.Printf("=== LADDER %s by %s: migrate %s, serve %s; %d migrations, the newest %d\n", store, stage.release, took, served, versions, newest)
	}
	fmt.Printf("=== LADDER %s keeps %d events, %d handoffs and %d document versions\n", store, len(held["events"]), len(held["handoffs"]), len(held["artifact_versions"]))
	if len(lost) > 0 {
		return fmt.Errorf("rows are gone: %q", lost)
	}
	return nil
}

// climbStores brings each restored Dispatch database to the release before this tree's, and answers why a store did not get there.
func climbStores(t *testing.T, programs, outputs string, databases map[string]string) map[string]string {
	t.Helper()
	failed := map[string]string{}
	var mu sync.Mutex
	var all sync.WaitGroup
	room := make(chan struct{}, lineLaddersAtOnce)
	for store, dsn := range databases {
		if strings.HasPrefix(store, "sealed") {
			fmt.Printf("=== LADDER %s is not needed: a release that runs this ladder's last program or a later one left it\n", store)
			continue
		}
		all.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			home := filepath.Join(os.Getenv("TEST_TMPDIR"), "ladder-"+store)
			log, err := os.Create(filepath.Join(outputs, "ladder-"+store+".log"))
			if err == nil {
				err = errors.Join(os.MkdirAll(home, 0o700), climbDispatch(t.Context(), programs, home, store, dsn, log), log.Close())
			}
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed[store] = err.Error()
				fmt.Printf("=== LADDER %s FAILED: %v\n", store, err)
			}
		})
	}
	all.Wait()
	return failed
}
