package daemon

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

var todoArchiveSHA256 = flag.String("line.archive", "", "the SHA-256 of the archive of stores, as the record of the run that wrote it binds it")

// TestLineTodoAfterTheIcebox boots this release again on the databases that it left with an issue in the icebox,
// has a person move the issue to todo, and prints each worker that starts and each prompt that one gets in 110 seconds.
func TestLineTodoAfterTheIcebox(t *testing.T) {
	const store = "icebox"
	if os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR") == "" {
		t.Skip("TEST_UNDECLARED_OUTPUTS_DIR is unset: only the target line_leave_test runs this")
	}
	ctx := context.Background()
	left := filepath.Join(os.Getenv("TEST_TMPDIR"), "left")
	if stores := unpackStores(t, filepath.Join(cmp.Or(os.Getenv("RT_INPUTS"), "/work/in"), "stores.tar.gz"), *todoArchiveSHA256, left); !slices.Contains(stores, store) {
		t.Fatalf("the archive holds %q, and no %s", stores, store)
	}
	boardDatabase := restoreStore(t, left, store)
	text, err := os.ReadFile(filepath.Join(left, store+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var facts lineFacts
	if err := json.Unmarshal(text, &facts); err != nil {
		t.Fatal(err)
	}
	daemonDatabase, err := testdb.DatabaseURL(os.Getenv("LEGION_TEST_PG_DSN"), "upg_"+store+"_daemon")
	if err != nil {
		t.Fatal(err)
	}
	bus := lineNATS(t)
	cfg := workflowConfig(t, bus)
	cfg.PostgresDSN = withoutPool(t, daemonDatabase)
	proof := newLiveProofWithConfig(t, cfg, false, false)
	proof.cfg.Project, proof.cfg.AdmissionCap, proof.cfg.Models = facts.Project, 8, []string{planProberModel}
	proof.cfg.Projects = map[string]config.Project{facts.Project: {}}
	if proof.project, err = claim.ProjectToken(facts.Project); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	silent := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(silent.Close)
	binary, _ := scratchDispatchClone(t, root)
	board := newScratchDispatch(t, root, binary, boardDatabase, filepath.Join(t.TempDir(), "home"))
	board.env = append(sharedScratchBroker().dispatchEnv(), "DISPATCH_GITHUB_API_BASE="+silent.URL)
	if err := os.MkdirAll(board.home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { board.stop() })
	board.start()
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.issues = []walkIssue{{key: facts.Issue, title: facts.Title, number: facts.Number}}
	r.on(facts.Issue)
	r.github.open("legion/"+r.key, r.number)
	r.boot()
	booted := time.Now()
	say := func(format string, args ...any) {
		fmt.Printf("OLDTODO +%.1fs %s\n", time.Since(booted).Seconds(), fmt.Sprintf(format, args...))
	}
	stands := func(when string) {
		issue := r.d.state().Issues[r.key]
		say("STATE %s: phase %s, status %s, generation %d", when, issue.Phase, issue.Status, issue.Generation)
		for _, query := range []string{
			`select 'claim ' || token || ' ' || state || ' generation ' || generation || ' session ' || coalesce(session, '') || ' process ' || (locator is not null) from claims order by token`,
			`select 'start ' || kind || ' ' || role || ' of ' || task || ' run ' || coalesce(run, '-') || ' generation ' || generation || ' at ' || started_at from step_starts order by started_at`,
			`select 'outbox ' || id || ' ' || kind || ' ' || left(payload::text, 300) from outbox order by id`,
		} {
			rows, err := r.st.Pool().Query(ctx, query)
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range lines {
				say("ROW %s: %s", when, line)
			}
		}
	}
	launches, prompts := map[string]int{}, map[string]int{}
	seen := map[string]bool{}
	watch := func(lasts time.Duration) {
		for end := time.Now().Add(lasts); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			for _, call := range r.rt.Calls() {
				if call.Method != "Spawn" && call.Method != "Resume" {
					continue
				}
				spec := call.Spec
				at := fmt.Sprintf("%s %d", spec.Claim, spec.Generation)
				if seen[at] {
					continue
				}
				seen[at] = true
				launches[string(spec.Role)]++
				say("LAUNCH %s of %s as %s, generation %d, session file %q", call.Method, spec.Claim, spec.Role, spec.Generation, spec.ResumeSessionFile)
				serveTodo(r, spec)
			}
			for _, c := range r.claims {
				select {
				case prompt := <-c.prompts:
					prompts[string(c.role)]++
					say("PROMPT to the %s in %s: %.900q", c.role, c.session, prompt.Message)
					c.startTurn(prompt)
					if c.role == claim.RoleArchitect {
						c.endTurn()
					}
				default:
				}
			}
		}
	}
	stands("after the boot")
	watch(40 * time.Second)
	say("IN THE ICEBOX for 40 s: launches %v, prompts %v", launches, prompts)
	r.personMoves("todo", "issue.updated")
	say("TODO by a person")
	for range 11 {
		watch(10 * time.Second)
		issue := r.d.state().Issues[r.key]
		say("STATE: phase %s, status %s, generation %d", issue.Phase, issue.Status, issue.Generation)
	}
	stands("110 s after the todo")
	say("RESULT launches %v, prompts %v", launches, prompts)
}

func serveTodo(r *ownerStepsRig, spec runtime.SpawnSpec) {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	session := strings.TrimSuffix(filepath.Base(spec.ResumeSessionFile), ".jsonl")
	if spec.ResumeSessionFile == "" {
		session = r.newSession(string(spec.Role))
	}
	model := cmp.Or(spec.Model, stepRecordsModel)
	if before := r.claims[spec.Claim]; before != nil {
		before.closeConn()
	}
	c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: r.key, tree: spec.Tree, role: claim.Role(spec.Role), session: session, model: model,
		setModel: model, bootToken: spec.BootToken, sh: dialCountingShim(t, address, spec.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(spec.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(spec.Generation)
	r.claims[spec.Claim] = c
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
