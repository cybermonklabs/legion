package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	lineStoresEnv      = "LINE_STORES"
	linePostgresEnv    = "LINE_POSTGRES"
	lineMergeCommit    = "00000000000000000000000000000000000003e8"
	lineSecondHead     = stepCommitsTested
	lineStoresAtOnce   = 5
	lineStoresPerStore = 9 * time.Minute
)

type upgradeFacts struct {
	Project, Issue, Root, Title, Role, Token, Session string
	Artifact                                          string
	Number                                            int
	Heads                                             []string
	Tokens                                            []string
	Live                                              []liveWorker
	State, Attempt                                    string
	Generation                                        uint64
	Process                                           bool
}

type liveWorker struct {
	Token, Issue, Role, Tree, Session, Secret, BootToken, Model, SetModel string
	Open                                                                  []string
	Counts                                                                map[string]uint64
	Read, OutsideForm                                                     uint64
	Overflowed                                                            bool
}

type databaseIdentity struct {
	Database, Server, Version, Migration, File, SHA256 string
	OID                                                uint32
	Bytes, Total                                       int64
	Rows                                               map[string]int64
}

// TestLineStores lets this release write each store of TestLineLeave in a process of its own, and leaves
// them, with their sums, in the test's output directory.
func TestLineStores(t *testing.T) {
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Skip("TEST_UNDECLARED_OUTPUTS_DIR is unset: only the target line_leave_test writes the stores")
	}
	out := filepath.Join(outputs, "stores")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	var failed []string
	var mu sync.Mutex
	var all sync.WaitGroup
	room := make(chan struct{}, lineStoresAtOnce)
	for _, name := range askedLineStores(t) {
		all.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			ctx, stop := context.WithTimeout(t.Context(), lineStoresPerStore)
			defer stop()
			child := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.count=1", "-test.timeout="+lineStoresPerStore.String(), "-test.run=^TestLineLeave$/^"+name+"$")
			child.Env = append(os.Environ(), lineStoresEnv+"="+out)
			began := time.Now()
			text, err := child.CombinedOutput()
			if problem := os.WriteFile(filepath.Join(outputs, name+".log"), text, 0o600); problem != nil {
				t.Error(problem)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = append(failed, name)
			}
			fmt.Printf("=== STORE %s after %s: %v\n", name, time.Since(began).Round(time.Second), err)
			for line := range strings.Lines(string(text)) {
				if strings.HasPrefix(line, "OLD ") || strings.Contains(line, "_test.go:") || strings.Contains(line, "--- FAIL") || strings.HasPrefix(line, "panic") {
					fmt.Printf("%.700s\n", strings.TrimRight(line, "\n"))
				}
			}
		})
	}
	all.Wait()
	files, err := filepath.Glob(filepath.Join(out, "*"))
	if err != nil {
		t.Fatal(err)
	}
	var sums strings.Builder
	for _, file := range files {
		sum, _ := sumOf(t, file)
		fmt.Fprintf(&sums, "%s  %s\n", sum, filepath.Base(file))
	}
	if err := os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("=== SUMS of %d files\n%s", len(files), sums.String())
	if len(failed) > 0 {
		slices.Sort(failed)
		t.Errorf("the old release left no store for %q", failed)
	}
}

func lineStoreNames() []string {
	return []string{"mergeowner", "mergedefault", "verifyowner", "verifydefault", "atstep", "returned", "stopped", "norecord", "contradicts",
		"testerpush", "testerpushmerged", "pushbetween", "pushbetweenmerged", "retaken", "accepting",
		"lostworker", "icebox", "linger", "stoppedbeside", "returnwaits", "passedwaits", "inputreturned", "signedwaits", "mergerwaits", "twotasks", "retroopen", "stoppedmerged",
		"planned", "plannedpaused", "reviewing", "reviewingpaused", "reviewed", "reviewedpaused", "backlog", "backlogpaused", "todountaken", "parkedicebox", "parkedbacklog", "releasedicebox", "signedbase", "signedbasegoes", "signedchange", "signedchangegoes", "mergedbase", "inputreturnedgoes"}
}

var lineStoresAsked = flag.String("line.stores", "", "the stores to write, by name with commas between; all of them when empty")

func askedLineStores(t *testing.T) []string {
	t.Helper()
	if *lineStoresAsked == "" {
		return lineStoreNames()
	}
	asked := strings.Split(*lineStoresAsked, ",")
	for _, name := range asked {
		if !slices.Contains(lineStoreNames(), name) {
			t.Fatalf("no store is named %q", name)
		}
	}
	return asked
}

func stopTask(t *testing.T, r *ownerStepsRig, architect *stepClaimant, task string) {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{"grantId": architect.grant(), "issue": r.key, "task": task}, false)
	if status != http.StatusOK {
		t.Fatalf("stop_task of %s = %d %s", task, status, body)
	}
}

func pushHead(r *ownerStepsRig, head string) {
	r.t.Helper()
	now := time.Now().UTC()
	r.github.mu.Lock()
	pull := r.github.find(r.number)
	before := pull.head
	pull.head, pull.updated = head, now
	r.github.mu.Unlock()
	if before == "" {
		before = stepRecordsHead
	}
	r.publishPullRequest(livePullRequestEvent{action: "synchronize", number: r.number, issue: r.key, head: head, base: "main", title: r.title(),
		updated: now, before: before, sender: stepRecordsPerson}, fmt.Sprintf("pr-%d-synchronize-%.8s", r.number, head))
	testwait.WithinPolling(r.t, 45*time.Second, 100*time.Millisecond, "the old daemon to read the pushed head "+head, func() bool {
		var held string
		if err := r.st.Pool().QueryRow(context.Background(), `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, r.number).Scan(&held); err != nil {
			r.t.Fatal(err)
		}
		return held == head
	})
}

func reviewAt(r *ownerStepsRig, reviewer *stepClaimant, event record.ReviewEvent, head string) {
	r.t.Helper()
	submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: reviewer.grant(), Event: event, Body: "The review of this head.",
		PullRequest: &api.ReviewPullRequest{Repo: liveRepo, Number: r.number}})
	if submitted.Head != head {
		r.t.Fatalf("the daemon posted the review at %s, want %s", submitted.Head, head)
	}
}

func mergeAs(r *ownerStepsRig, head, commit string) {
	r.t.Helper()
	r.awaitLaunch(r.token(claim.RoleMerger))
	r.github.merged(r.number)
	r.github.mu.Lock()
	r.github.find(r.number).mergeSHA = commit
	r.github.mu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(r.number), "merged": "true",
		"merge_commit_sha": commit, "head_sha": head, "base_ref": "main", "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github", fmt.Sprintf("pr-%d-merged", r.number), string(payload))
	r.waitPhaseOf(r.key, phase.Verifying, phase.Done)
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

func dumpDatabase(t *testing.T, dsn, file string) databaseIdentity {
	t.Helper()
	ctx := context.Background()
	dsn = withoutPool(t, dsn)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	identity := databaseIdentity{File: filepath.Base(file), Rows: map[string]int64{}}
	if err := conn.QueryRow(ctx, `select current_database(), (select oid from pg_database where datname = current_database()),
		(select system_identifier::text from pg_control_system()), current_setting('server_version')`).
		Scan(&identity.Database, &identity.OID, &identity.Server, &identity.Version); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `select format('%I.%I', schemaname, tablename) from pg_tables where schemaname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var count int64
		if err := conn.QueryRow(ctx, `select count(*) from `+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count > 0 {
			identity.Rows[table] = count
			identity.Total += count
		}
		if strings.HasSuffix(table, ".schema_version") {
			if err := conn.QueryRow(ctx, `select max(version)::text from `+table).Scan(&identity.Migration); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if identity.Total == 0 {
		t.Fatalf("the database %s holds no row", identity.Database)
	}
	program := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.Dir(os.Getenv(linePostgresEnv)), "pg_dump")
	dump := exec.Command(program, "--format=custom", "--no-owner", "--no-privileges", "--file="+file, "--dbname="+dsn)
	if text, err := dump.CombinedOutput(); err != nil {
		t.Fatalf("dump %s with %s: %v\n%s", identity.Database, program, err, text)
	}
	identity.SHA256, identity.Bytes = sumOf(t, file)
	return identity
}

func sumOf(t *testing.T, file string) (string, int64) {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), int64(len(text))
}
