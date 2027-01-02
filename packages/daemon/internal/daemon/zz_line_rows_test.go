package daemon

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	lineRowsAtOnce = 12
	lineRowLasts   = 22 * time.Minute
)

// lineArchiveNames are the archives of stores in the order of the sums that -line.archive gives.
var lineArchiveNames = []string{"stores.tar.gz", "stores-2.tar.gz", "stores-3.tar.gz", "stores-4.tar.gz", "stores-5.tar.gz", "stores-6.tar.gz"}

var (
	lineRowsAsked     = flag.String("line.rows", "", "the rows of TestLineRows to run, by id and comma; all of them without it")
	lineArchiveSHA256 = flag.String("line.archive", "", "the SHA-256 of each archive of stores, as the record of the run that wrote it binds it, with commas between them")
)

type databaseIdentity struct {
	Database, Server, Version, Migration, File, SHA256 string
	OID                                                uint32
	Bytes, Total                                       int64
	Rows                                               map[string]int64
}

// TestLineRows restores the stores that the release before this one wrote, each from a file whose sum the
// record of its run binds, and runs each row of TestLineTake on copies of them in a process of its own.
func TestLineRows(t *testing.T) {
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Skip("TEST_UNDECLARED_OUTPUTS_DIR is unset: only the target line_take_test runs the rows")
	}
	rows := slices.Clone(lineRows)
	if *lineRowsAsked != "" {
		asked := strings.Split(*lineRowsAsked, ",")
		rows = slices.DeleteFunc(rows, func(row lineRow) bool { return !slices.Contains(asked, row.id) })
		if len(rows) != len(asked) {
			t.Fatalf("-line.rows=%s names a row that TestLineRows does not have", *lineRowsAsked)
		}
	}
	inputs := os.Getenv("RT_INPUTS")
	fmt.Printf("=== INPUT RT_INPUTS reads %q in the test\n", inputs)
	if inputs == "" {
		inputs = "/work/in"
	}
	if *lineArchiveSHA256 == "" {
		t.Fatal("-line.archive is missing: the test takes no archive whose sum it is not told")
	}
	left := filepath.Join(os.Getenv("TEST_TMPDIR"), "left")
	archives := strings.Split(*lineArchiveSHA256, ",")
	if len(archives) > len(lineArchiveNames) {
		t.Fatalf("-line.archive names %d archives, and the test takes %d", len(archives), len(lineArchiveNames))
	}
	var stores []string
	for i, sum := range archives {
		for _, store := range unpackStores(t, filepath.Join(inputs, lineArchiveNames[i]), sum, left) {
			if slices.Contains(stores, store) {
				t.Fatalf("two archives hold the store %s", store)
			}
			stores = append(stores, store)
		}
	}
	failed := map[string]string{}
	missing := map[string]bool{}
	for _, row := range rows {
		if !slices.Contains(stores, row.store) {
			missing[row.store] = true
			continue
		}
	}
	programs := filepath.Join(os.Getenv("TEST_TMPDIR"), "programs")
	unpackDispatchPrograms(t, filepath.Join(inputs, linePrograms), programs)
	boards := map[string]string{}
	for _, store := range stores {
		if slices.ContainsFunc(rows, func(row lineRow) bool { return row.store == store }) {
			boards[store] = restoreStore(t, left, store)
		}
	}
	unclimbed := climbStores(t, programs, outputs, boards)
	var mu sync.Mutex
	var all sync.WaitGroup
	room := make(chan struct{}, lineRowsAtOnce)
	began := time.Now()
	for _, row := range rows {
		if missing[row.store] {
			failed[row.id] = "NOT RUN: the old release left no store " + row.store
			continue
		}
		if why := unclimbed[row.store]; why != "" {
			failed[row.id] = "NOT RUN: the Dispatch database of " + row.store + " did not reach this tree's release: " + why
			continue
		}
		all.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			ctx, stop := context.WithTimeout(t.Context(), lineRowLasts)
			defer stop()
			child := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.count=1", "-test.timeout="+lineRowLasts.String(), "-test.run=^TestLineTake$/^"+row.id+"$")
			child.Env = append(os.Environ(), "UPGRADE_OUT="+left, "UPGRADE_DISPATCH="+filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_BUILD_DISPATCH")))
			text, err := child.CombinedOutput()
			if problem := os.WriteFile(filepath.Join(outputs, row.id+".log"), text, 0o600); problem != nil {
				t.Error(problem)
			}
			mu.Lock()
			defer mu.Unlock()
			result := "no verdict"
			fmt.Printf("=== ROW %s on %s ended at +%s: %v\n", row.id, row.store, time.Since(began).Round(time.Second), err)
			for line := range strings.Lines(string(text)) {
				line = strings.TrimRight(line, "\n")
				if strings.Contains(line, " VERDICT ") {
					_, result, _ = strings.Cut(line, " VERDICT ")
				}
				for _, mark := range []string{" CHECK ", " VERDICT ", " ROWS ", " MERGE REPORT ", " CLOSE ", " MERGERS ", " START ", " CARRIED", " HELD", " LINGER ", " IMPORT GAP ", " SIGNED ", " BY HAND ", " MOVED ", " SEAL ", "_test.go:", "--- FAIL"} {
					if strings.Contains(line, mark) {
						fmt.Printf("%.900s\n", line)
						break
					}
				}
			}
			failed[row.id] = result
		})
	}
	all.Wait()
	sumStores(t, filepath.Join(outputs, "stores"))
	fmt.Println("=== TABLE")
	for _, row := range rows {
		fmt.Printf("TABLE %s: %.700s\n", row.id, failed[row.id])
		if !strings.HasPrefix(failed[row.id], "GREEN") {
			t.Errorf("the row %s is not green", row.id)
		}
	}
}

func unpackStores(t *testing.T, archive, want, into string) []string {
	t.Helper()
	if err := os.MkdirAll(into, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatalf("the test does not see its input: %v", err)
	}
	defer file.Close()
	whole := sha256.New()
	text := io.TeeReader(file, whole)
	unzipped, err := gzip.NewReader(text)
	if err != nil {
		t.Fatal(err)
	}
	sums, names := map[string]string{}, ""
	for members := tar.NewReader(unzipped); ; {
		member, err := members.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		at := strings.LastIndex(member.Name, "/stores/")
		if at < 0 || member.Typeflag != tar.TypeReg {
			continue
		}
		name := member.Name[at+len("/stores/"):]
		if name != filepath.Base(name) {
			t.Fatalf("the archive holds %s below its stores", member.Name)
		}
		stored, err := io.ReadAll(members)
		if err != nil {
			t.Fatal(err)
		}
		if name == "SHA256SUMS" {
			names = string(stored)
			continue
		}
		sum := sha256.Sum256(stored)
		sums[name] = hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(into, name), stored, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.Copy(io.Discard, text); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(whole.Sum(nil)); got != want {
		t.Fatalf("the archive %s has the sum %s, want %s, which the record of its run binds", archive, got, want)
	}
	fmt.Printf("=== INPUT %s has the sum %s\n", archive, want)
	var stores []string
	for line := range strings.Lines(names) {
		sum, name, _ := strings.Cut(strings.TrimSpace(line), "  ")
		if sums[name] != sum {
			t.Fatalf("the input %s has the sum %q, and the old release wrote %q", name, sums[name], sum)
		}
		fmt.Printf("=== INPUT %s %s\n", sum, name)
		if store, found := strings.CutSuffix(name, ".identity.json"); found {
			stores = append(stores, store)
		}
	}
	return stores
}

// withoutPool takes out of dsn the settings that only a pool reads: PostgreSQL's own programs refuse them.
func withoutPool(t *testing.T, dsn string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	for name := range query {
		if strings.HasPrefix(name, "pool_") {
			query.Del(name)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// restoreStore restores both databases of store and answers the address of its Dispatch database.
func restoreStore(t *testing.T, left, store string) string {
	t.Helper()
	ctx := context.Background()
	text, err := os.ReadFile(filepath.Join(left, store+".identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identities []databaseIdentity
	if err := json.Unmarshal(text, &identities); err != nil || len(identities) != 2 {
		t.Fatalf("the identities of %s: %d, %v", store, len(identities), err)
	}
	server := os.Getenv("LEGION_TEST_PG_DSN")
	admin, err := pgx.Connect(ctx, withoutPool(t, server))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	makeDispatchRoles(t, admin)
	board := ""
	program := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.Dir(os.Getenv("LINE_POSTGRES")), "pg_restore")
	for i, name := range []string{"upg_" + store + "_daemon", "upg_" + store + "_dispatch"} {
		if _, err := admin.Exec(ctx, `create database `+name); err != nil {
			t.Fatal(err)
		}
		dsn, err := testdb.DatabaseURL(server, name)
		if err != nil {
			t.Fatal(err)
		}
		dsn = withoutPool(t, dsn)
		restore := []string{"--no-owner", "--exit-on-error", "--dbname=" + dsn, filepath.Join(left, identities[i].File)}
		if i == 0 {
			restore = append([]string{"--no-privileges"}, restore...)
		} else {
			board = dsn
		}
		if text, err := exec.Command(program, restore...).CombinedOutput(); err != nil {
			t.Fatalf("restore %s: %v\n%s", name, err, text)
		}
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		for table, want := range identities[i].Rows {
			var got int64
			if err := conn.QueryRow(ctx, `select count(*) from `+table).Scan(&got); err != nil || got != want {
				t.Fatalf("%s holds %d rows of %s after its restore, want %d: %v", name, got, table, want, err)
			}
		}
		if err := conn.Close(ctx); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("=== RESTORED %s from database %s of server %s at migration %s: %d rows in %d tables\n", name, identities[i].Database, identities[i].Server, identities[i].Migration, identities[i].Total, len(identities[i].Rows))
	}
	return board
}
