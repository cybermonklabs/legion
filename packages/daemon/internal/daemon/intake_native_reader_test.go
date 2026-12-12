//go:build intake_harness && unix

package daemon

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var readersInputFlag = flag.String("intake-native-reader-input", "", "private JSON input for TestIntakeNativeReaderProcess only")

type readersNativeInput struct {
	Project           string `json:"project"`
	Repo              string `json:"repo"`
	NATSURLs          string `json:"nats_urls"`
	NATSSeedFile      string `json:"nats_seed_file"`
	DispatchURL       string `json:"dispatch_url"`
	DispatchTokenFile string `json:"dispatch_token_file"`
	ReadyFile         string `json:"ready_file"`
	Heads             []struct {
		Number int    `json:"number"`
		SHA    string `json:"sha"`
	} `json:"heads"`
}

// TestIntakeNativeReaderProcess is an external whole-daemon fixture. Its caller
// compiles this package and starts only this named test, with an explicit file
// flag; it never starts a copy of itself. TestMain may guard LEGION_* normally.
//
// Only GitHub credentials/API and the worker runtime are stand-ins. In particular,
// this runs production run through startDaemonLogging, with the real wall clock,
// startup, heardAtBoot, DeliverNew intake, decoder, fact serializer, workflow,
// record store, outbox and HTTP server. It installs no fact/store/reader override.
func TestIntakeNativeReaderProcess(t *testing.T) {
	// Not parallel: this is the one named long-lived helper process of a native proof.
	if *readersInputFlag == "" {
		t.Skip("only the native harness starts this named helper with its private input flag")
	}
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required; a skipped helper is not a reader")
	}
	inputBytes, err := os.ReadFile(*readersInputFlag)
	if err != nil {
		t.Fatal("read native reader input:", err)
	}
	var input readersNativeInput
	decoder := json.NewDecoder(strings.NewReader(string(inputBytes)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		t.Fatal("decode native reader input:", err)
	}
	if input.Project == "" || input.Repo == "" || input.NATSURLs == "" || input.NATSSeedFile == "" || input.DispatchURL == "" || input.DispatchTokenFile == "" || input.ReadyFile == "" || len(input.Heads) == 0 {
		t.Fatal("native reader input is incomplete")
	}
	cfg := workflowConfigOn(t, input.NATSURLs, func(*testing.T, string) string { return input.DispatchURL })
	cfg.Project = input.Project
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.NatsURLs = strings.Split(input.NATSURLs, ",")
	cfg.NatsDaemonNkeySeedFile = input.NATSSeedFile
	cfg.DispatchTokenFile = input.DispatchTokenFile

	// Repository membership and PR records precede boot: heardAtBoot reads the
	// issue records, and recordedPullRequest refuses an unrecorded checks fact.
	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal("open private daemon database")
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	records := record.NewStore()
	for _, head := range input.Heads {
		if head.Number <= 0 || len(head.SHA) != 40 {
			t.Fatal("invalid native reader head")
		}
		var issue struct {
			Key string `json:"key"`
		}
		title := fmt.Sprintf("head%d%s", head.Number, randomSuffix(t))
		// The heads' issues are alike by design (one per pull request of one repository), so
		// the create passes Dispatch's near-copy refusal with force, as a filer does who means
		// a second issue. Each names the readers' repository as its own: the daemon applies a
		// checks settlement to a pull request only where its issue's repository is the
		// settlement's (workflow ownPullRequest), and an issue with none takes the project's.
		dispatchCall(t, input.DispatchURL, "POST", "/api/v1/issues", map[string]any{
			"project": input.Project,
			"title":   title,
			"spec":    "Observe native checks without launching an issue worker.",
			"repo":    input.Repo,
			"force":   true,
		}, &issue)
		if issue.Key == "" {
			t.Fatal("Dispatch returned no issue key")
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutIssue(ctx, tx, record.Issue{
				Key:            issue.Key,
				Tree:           issue.Key,
				Project:        input.Project,
				Repo:           input.Repo,
				GitHubRepo:     input.Repo,
				DefaultBranch:  "main",
				Title:          title,
				Phase:          phase.Done,
				Status:         "triage",
				DispatchStatus: "triage",
				Rank:           "U" + strconv.Itoa(head.Number),
				Generation:     1,
			}); err != nil {
				return err
			}
			// This is a real pre-existing unchained head arrival, not a journal:
			// production classify opens its normal bounded head_run, whose steps
			// retain the subsequent settlements in application order. No push is
			// fabricated to close it during the observation interval.
			before := strings.Repeat("0", 39) + "1"
			if before == head.SHA {
				before = strings.Repeat("0", 39) + "2"
			}
			pr := record.PullRequest{
				Issue:         issue.Key,
				Repo:          input.Repo,
				Number:        head.Number,
				Branch:        fmt.Sprintf("native-readers-%d", head.Number),
				Base:          "main",
				HeadSHA:       before,
				State:         record.PullRequestOpen,
				Failing:       []string{},
				HeadUpdatedAt: time.Now().UTC(),
			}
			pr = classify.AdvancePullRequestHead(pr, classify.Arrival{Before: before}, head.SHA)
			if pr.Run == nil {
				return fmt.Errorf("native reader seed opened no head run")
			}
			return records.PutPullRequest(ctx, tx, pr)
		}); err != nil {
			t.Fatal("seed native reader records:", err)
		}
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.clock = nil // fakeRuntime's machine clock is not part of this native proof.
	o.controllerFirstWake = time.Hour
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = readersDaemonGitHub(t)
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))
	parsed, err := pgxpool.ParseConfig(cfg.PostgresDSN)
	if err != nil {
		t.Fatal("read the daemon database name")
	}
	// The stop context is armed before the ready file exists: the harness's
	// SIGTERM after readiness must reach the return below, which runs the test's
	// cleanups, never SIGTERM's default action, which ends the process without them.
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	ready, err := json.MarshalIndent(map[string]any{
		"database":   parsed.ConnConfig.Database,
		"daemon_url": d.base,
		"consumer":   "legion-go-" + cfg.Project + "-github",
		"repo":       input.Repo,
		"heads":      input.Heads,
		"startup":    "production run",
		"stand_ins":  []string{"GitHub API and App credentials", "worker runtime"},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(input.ReadyFile), 0o700); err != nil {
		t.Fatal(err)
	}
	tmpReady := input.ReadyFile + ".tmp"
	if err := os.WriteFile(tmpReady, append(ready, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpReady, input.ReadyFile); err != nil {
		_ = os.Remove(tmpReady)
		t.Fatal(err)
	}
	<-stop.Done()
}

// readersDaemonGitHub answers the repository, default-branch ref, branch create
// and reviewer permission lookups the daemon makes during boot and intake.
func readersDaemonGitHub(t *testing.T) string {
	t.Helper()
	const head = "c0ffee0123456789abcdef0123456789abcdef01"
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepo := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if !isRepo || len(parts) < 2 {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		owner, name := parts[0], parts[1]
		tail := ""
		if len(parts) == 3 {
			tail = parts[2]
		}
		switch {
		case r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
		case r.Method == http.MethodPost && tail == "git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion","object":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(tail, "collaborators/") && strings.HasSuffix(tail, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(tail, "collaborators/"), "/permission")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"permission": "write",
				"user":       map[string]string{"login": login},
			})
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}})
}
