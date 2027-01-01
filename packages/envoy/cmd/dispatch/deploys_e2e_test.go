package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	generationBuild    = "1111111111111111111111111111111111111111"
	generationRollback = "2222222222222222222222222222222222222222"
)

const generationSession = "0195d1a0-7389-7000-8000-00000000e2e0"

type listedDeploy struct {
	ID                int64   `json:"id"`
	Program           string  `json:"program"`
	Commit            string  `json:"commit"`
	Generation        *int64  `json:"generation"`
	ConfigFingerprint *string `json:"config_fingerprint"`
}

func (d listedDeploy) String() string {
	generation, fingerprint := "none", "none"
	if d.Generation != nil {
		generation = fmt.Sprint(*d.Generation)
	}
	if d.ConfigFingerprint != nil {
		fingerprint = *d.ConfigFingerprint
	}
	return fmt.Sprintf("deploy %d of %s at %s, generation %s, fingerprint %s", d.ID, d.Program, d.Commit, generation, fingerprint)
}

func startGenerationGitHub(t *testing.T) (url string, proofs *atomic.Int64) {
	t.Helper()
	proofs = new(atomic.Int64)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/installation":
			_, _ = io.WriteString(w, `{"id":1,"app_slug":"deploys-e2e","permissions":{"contents":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_deploys","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/widgets/commits/"+generationBuild || r.URL.Path == "/repos/acme/widgets/commits/"+generationRollback):
			proofs.Add(1)
			_, _ = fmt.Fprintf(w, `{"sha":%q}`, strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/commits/"))
		default:
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}}), proofs
}

func TestDeploysByGeneration(t *testing.T) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	_, pemText := githubtest.Key(t)
	github, proofs := startGenerationGitHub(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: map[string]string{
		"DISPATCH_APP_CLIENT_ID":   "Iv1.deployse2e",
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": github,
	}})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})

	bun, cli := e2eDispatchCLI(t)
	current := func(t *testing.T) listedDeploy {
		t.Helper()
		home := t.TempDir()
		cmd := exec.CommandContext(testwait.Context(t), bun, cli, "deploys", "--repo", "acme/widgets", "--json")
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
			"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + generationSession,
			"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("dispatch deploys --repo acme/widgets --json: %v\n%s%s", err, stdout.String(), stderr.String())
		}
		var listed struct {
			Repo    string         `json:"repo"`
			Deploys []listedDeploy `json:"deploys"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
			t.Fatalf("decode dispatch deploys: %v\n%s", err, stdout.String())
		}
		if len(listed.Deploys) != 1 {
			t.Fatalf("dispatch deploys lists %d deploys of acme/widgets, want the one program's: %s", len(listed.Deploys), stdout.String())
		}
		t.Logf("dispatch deploys --repo acme/widgets: %s", listed.Deploys[0])
		return listed.Deploys[0]
	}
	post := func(t *testing.T, commit string, generation int64, fingerprint string) (int, listedDeploy, string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"repo": "acme/widgets", "program": "widgets", "commit": commit,
			"generation": generation, "config_fingerprint": fingerprint,
		})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequest(http.MethodPost, process.url("/api/v2/deploys"), bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", dispatchTestLogin)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("POST /api/v2/deploys: %v", err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		var deploy listedDeploy
		if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
			if err := json.Unmarshal(answer, &deploy); err != nil {
				t.Fatalf("decode the deploy: %v\n%s", err, answer)
			}
		}
		t.Logf("POST /api/v2/deploys %s: HTTP %d %s", body, response.StatusCode, bytes.TrimSpace(answer))
		return response.StatusCode, deploy, string(answer)
	}

	type step struct {
		name        string
		commit      string
		generation  int64
		fingerprint string
		status      int
		refusal     string
		same        string
		repeat      bool
	}
	steps := []step{
		{name: "a first deploy at generation 1", commit: generationBuild, generation: 1, fingerprint: "config-1", status: http.StatusCreated},
		{name: "a config-only roll at generation 2", commit: generationBuild, generation: 2, fingerprint: "config-2", status: http.StatusCreated},
		{name: "generation 2 again", commit: generationBuild, generation: 2, fingerprint: "config-2", status: http.StatusOK, same: "a config-only roll at generation 2", repeat: true},
		{name: "a rollback to an older build at generation 4", commit: generationRollback, generation: 4, fingerprint: "config-4", status: http.StatusCreated},
		{name: "generation 3, below the newest", commit: generationBuild, generation: 3, fingerprint: "config-3", status: http.StatusConflict, refusal: "DEPLOY_NOT_NEWEST", same: "a rollback to an older build at generation 4"},
		{name: "generation 4 again", commit: generationRollback, generation: 4, fingerprint: "config-4", status: http.StatusOK, same: "a rollback to an older build at generation 4", repeat: true},
	}
	read := map[string]listedDeploy{}
	ids := map[int64]string{}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			proved := proofs.Load()
			status, answered, body := post(t, s.commit, s.generation, s.fingerprint)
			if status != s.status || !strings.Contains(body, s.refusal) {
				t.Fatalf("POST answered HTTP %d %s, want %d %s", status, body, s.status, s.refusal)
			}
			if s.repeat && proofs.Load() != proved {
				t.Fatalf("a repeat asked the GitHub stand-in for its commit")
			}
			if !s.repeat && proofs.Load() == proved {
				t.Fatalf("the post asked the GitHub stand-in for no commit, so the deploy's commit went unproved")
			}
			got := current(t)
			want := listedDeploy{ID: got.ID, Program: "widgets", Commit: s.commit, Generation: &s.generation, ConfigFingerprint: &s.fingerprint}
			if s.same != "" {
				want = read[s.same]
			}
			if got.String() != want.String() {
				t.Fatalf("the current deploy is %s, want %s", got, want)
			}
			if s.refusal == "" && answered.ID != got.ID {
				t.Fatalf("the post answered deploy %d, and the current deploy is %d", answered.ID, got.ID)
			}
			if first, seen := ids[got.ID]; s.same == "" && seen {
				t.Fatalf("%s's current deploy is %d, the deploy of %q: want a deploy of its own", s.name, got.ID, first)
			}
			ids[got.ID] = s.name
			read[s.name] = got
		})
	}
}

const deployReceiptsMigration = "20270101022739_deploys_current_and_receipts"

func TestDeployPointerRefusesADatabaseWithAMigrationStillToApplyAndAppliesNone(t *testing.T) {
	t.Parallel()
	down, err := fs.ReadFile(store.Migrations(), "migrations/"+deployReceiptsMigration+".down.sql")
	if err != nil {
		t.Fatalf("read %s.down.sql: %v", deployReceiptsMigration, err)
	}
	t.Run("check on a migrated database", func(t *testing.T) {
		t.Parallel()
		var out, errOut bytes.Buffer
		code := deployPointerCommand(testwait.Context(t), []string{"check"}, databaseURLOf(t, storetest.Open(t)), &out, &errOut)
		if code != 0 || !strings.Contains(out.String(), "pairs agree with their latest deploy") {
			t.Errorf("deploy-pointer check on a migrated database exited %d and wrote\n%s%s\nwant 0 and the count of pairs that agree", code, &out, &errOut)
		}
	})
	t.Run("check on a database that lacks a migration the baseline covers", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `delete from schema_migrations where version = 20261211125128`); err != nil {
			t.Fatalf("delete the row of the covered migration: %v", err)
		}
		var out, errOut bytes.Buffer
		code := deployPointerCommand(ctx, []string{"check"}, databaseURLOf(t, database), &out, &errOut)
		if code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "the first 20261211125128") || !strings.Contains(errOut.String(), store.ReleasesWithCoveredFiles) {
			t.Errorf("deploy-pointer check exited %d and wrote\n%s%s\nwant 1 and a refusal naming version 20261211125128 and %s", code, &out, &errOut, store.ReleasesWithCoveredFiles)
		}
	})
	pending := []string{deployReceiptsMigration + ".up.sql"}
	for _, args := range [][]string{{"check"}, {"check", "--reconcile"}, {"switch", "--reconcile"}} {
		mode := strings.Join(args, " ")
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			if err := storetest.RunScript(ctx, database.Pool, string(down)); err != nil {
				t.Fatalf("run %s.down.sql: %v", deployReceiptsMigration, err)
			}
			databaseURL := databaseURLOf(t, database)
			if owed := migrationsStillToApply(t, databaseURL); !slices.Equal(owed, pending) {
				t.Fatalf("after %s.down.sql the database has %v still to apply, want %v", deployReceiptsMigration, owed, pending)
			}
			before := schemaMigrationRows(t, database)
			var out, errOut bytes.Buffer
			code := deployPointerCommand(ctx, args, databaseURL, &out, &errOut)
			if code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), pending[0]+" still to apply") {
				t.Errorf("deploy-pointer %s exited %d and wrote\n%s%s\nwant 1 and a refusal naming %s, still to apply", mode, code, &out, &errOut, pending[0])
			}
			if after := schemaMigrationRows(t, database); !slices.Equal(after, before) {
				t.Errorf("after deploy-pointer %s schema_migrations holds\n%s\nwant it as before\n%s", mode, strings.Join(after, "\n"), strings.Join(before, "\n"))
			}
			if owed := migrationsStillToApply(t, databaseURL); !slices.Equal(owed, pending) {
				t.Errorf("after deploy-pointer %s the database has %v still to apply, want %v", mode, owed, pending)
			}
			var columns int
			if err := database.Pool.QueryRow(ctx, `select count(*) from information_schema.columns
				where table_schema = 'public' and table_name = 'deploys' and column_name = 'current'`).Scan(&columns); err != nil {
				t.Fatalf("look up deploys.current: %v", err)
			}
			if columns != 0 {
				t.Errorf("after deploy-pointer %s the column deploys.current stands, which only %s adds", mode, pending[0])
			}
		})
	}
}

func migrationsStillToApply(t *testing.T, databaseURL string) []string {
	t.Helper()
	check, err := store.CheckVersions(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("read the migrations the database has still to apply: %v", err)
	}
	return check.Pending
}

func schemaMigrationRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select format('%s %s %s %s', version, name, checksum, applied_checksum)
		from schema_migrations order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return recorded
}
