//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const (
	costReadReadings = 200
	costWarmUp       = 1
	costSigningKey   = "graph-cost-signing-key"
	costLogin        = dispatchTestLogin
)

type costArm struct {
	name        string
	head        bool
	server      *dispatchProcess
	databaseURL string
	pool        *pgxpool.Pool
}

func startCostArms(t *testing.T) (*costArm, *costArm) {
	t.Helper()
	listener := startBusEnvoy(t)
	listener.Anyone(func(id string) envoytest.Session {
		return envoytest.Live(id, "the cost run's session", "btw", "aside", "steer")
	})
	_, baseNATS := testnats.Start(t)
	older := baseBuild(t)
	head := startCostArm(t, "this child", true, dispatchOptions{
		NATSURL:    listener.natsURL,
		SigningKey: costSigningKey,
		Env:        listener.env(),
	})
	base := startCostArm(t, "the base build", false, dispatchOptions{
		Binary:       older,
		EarlierBuild: true,
		NATSURL:      baseNATS,
		SigningKey:   costSigningKey,
		Env:          apitest.EachBuildsSettings(olderListener(t)),
	})
	t.Logf("arm %q is this working copy's build, serving %s", head.name, costDatabaseName(head.databaseURL))
	t.Logf("arm %q is %s, serving %s", base.name, older, costDatabaseName(base.databaseURL))
	return head, base
}

func baseBuild(t *testing.T) string {
	t.Helper()
	return baseBuildOf(t, testbaseline.Commit(t), testbaseline.Variable)
}

func baseBuildOf(t *testing.T, commit, variable string) string {
	t.Helper()
	root := testbaseline.Git(t, ".", "rev-parse", "--show-toplevel")
	source := testtmp.Dir(t, filepath.Join("packages", "envoy"))
	archive := exec.Command("git", "-C", root, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Start(); err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	if err := archive.Wait(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	command := cmdtest.StampedCommand("envoy-dispatch-base", commit, serverTag)
	command.Dir = filepath.Join(source, "packages", "envoy")
	command.Target = "./cmd/dispatch"
	command.Env = os.Environ()
	binary := cmdtest.BuildCommand(t, command)
	t.Logf("the older build is %s, from %s, the commit %s names, stamped with that commit", binary, commit, variable)
	return binary
}

func startCostArm(t *testing.T, name string, head bool, options dispatchOptions) *costArm {
	t.Helper()
	databaseURL := storetest.Empty(t)
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open %s's own connections: %v", name, err)
	}
	t.Cleanup(pool.Close)
	server := startDispatchProcessWith(t, databaseURL, options)
	server.waitHealthy(t)
	return &costArm{name: name, head: head, server: server, databaseURL: databaseURL, pool: pool}
}

func costDatabaseName(databaseURL string) string {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "a database whose URL does not parse"
	}
	return strings.TrimPrefix(parsed.Path, "/")
}

func olderListener(t *testing.T) string {
	t.Helper()
	stand := envoytest.New(t)
	stand.Anyone(func(id string) envoytest.Session { return envoytest.Live(id, "agent") })
	server := httptest.NewServer(apitest.EachBuildsEnvoy(stand, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			_, _ = fmt.Fprintf(w,
				`{"session_id":%q,"title":"the cost run's session","capabilities":["btw","aside","steer"]}`, session)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"cost-envelope","recipient":"cost"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	t.Cleanup(server.Close)
	return server.URL
}

type costReading struct {
	operation, arm string
	shape          string
	runs           []time.Duration
}

func (r costReading) percentile(quantile float64) time.Duration {
	if len(r.runs) == 0 {
		return 0
	}
	sorted := slices.Clone(r.runs)
	slices.Sort(sorted)
	rank := int(math.Ceil(quantile * float64(len(sorted))))
	rank = max(rank, 1)
	rank = min(rank, len(sorted))
	return sorted[rank-1]
}

func (r costReading) p50() time.Duration { return r.percentile(0.50) }

func (r costReading) p99() time.Duration { return r.percentile(0.99) }

func (r costReading) printed() string {
	parts := make([]string, len(r.runs))
	for index, run := range r.runs {
		parts[index] = strconv.FormatFloat(costMilliseconds(run), 'f', 1, 64)
	}
	return strings.Join(parts, " ")
}

func costMilliseconds(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}

func costInterleaved(
	t *testing.T, operation, shape string, runs int, arms []*costArm,
	take func(arm *costArm, run int) time.Duration,
) map[*costArm]costReading {
	t.Helper()
	readings := map[*costArm]costReading{}
	for _, arm := range arms {
		readings[arm] = costReading{operation: operation, arm: arm.name, shape: shape, runs: make([]time.Duration, 0, runs)}
		for warm := range costWarmUp {
			take(arm, -1-warm)
		}
	}
	for run := range runs {
		order := slices.Clone(arms)
		if run%2 == 1 {
			slices.Reverse(order)
		}
		for _, arm := range order {
			reading := readings[arm]
			reading.runs = append(reading.runs, take(arm, run))
			readings[arm] = reading
		}
	}
	return readings
}

func (a *costArm) timedAnswer(t *testing.T, method, path, body string) (time.Duration, httpAnswer) {
	t.Helper()
	start := time.Now()
	answer, err := a.server.trySend(method, path, body, asUser(costLogin))
	taken := time.Since(start)
	if err != nil {
		t.Fatalf("%s: %s %s: %v", a.name, method, path, err)
	}
	return taken, answer
}

func (a *costArm) count(t *testing.T, statement string, args ...any) int64 {
	t.Helper()
	var counted int64
	if err := a.pool.QueryRow(context.Background(), statement, args...).Scan(&counted); err != nil {
		t.Fatalf("%s: %s: %v", a.name, statement, err)
	}
	return counted
}

func (p *dispatchProcess) documentUpload(t *testing.T, issue, name, content, login string) string {
	t.Helper()
	upload := map[string]any{"name": name, "content": content}
	answer := p.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/"+url.PathEscape(name)+"/text", "", asUser(login))
	switch answer.status {
	case http.StatusNotFound:
	case http.StatusOK:
		var document struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(answer.body, &document); err != nil || document.Token == "" {
			t.Fatalf("read the token of %s's document %s: %v: %s", issue, name, err, answer)
		}
		upload["precondition"] = map[string]string{"document": document.Token}
	default:
		t.Fatalf("read %s's document %s: %s", issue, name, answer)
	}
	body, err := json.Marshal(upload)
	if err != nil {
		t.Fatalf("encode the upload of %s: %v", name, err)
	}
	return string(body)
}

func costTableOf(t *testing.T, readings []costReading) {
	t.Helper()
	t.Log("reading\tshape\tarm\tp50 ms\tp95 ms\tp99 ms\truns")
	for _, reading := range readings {
		t.Logf("%s\t%s\t%s\t%.1f\t%.1f\t%.1f\t%d",
			reading.operation, reading.shape, reading.arm, costMilliseconds(reading.p50()),
			costMilliseconds(reading.percentile(0.95)), costMilliseconds(reading.p99()), len(reading.runs))
	}
	t.Log("every reading, in the order it was taken, in milliseconds:")
	for _, reading := range readings {
		t.Logf("%s\t%s\t%s\t%s", reading.operation, reading.shape, reading.arm, reading.printed())
	}
}

func costBlockIndexDrained(t *testing.T, arm *costArm) {
	t.Helper()
	owedRead := `select count(*) from document_block_versions where version is null`
	if arm.head {
		owedRead = `select (select count(*) from document_block_versions where version is null or store_owed_at is not null)
			+ (select case when exists (select 1 from block_index_event_cursors)
			               and not exists (select 1 from block_index_event_cursors
			                               where event_id < (select coalesce(max(id), 0) from events))
			          then 0 else 1 end)`
	}
	testwait.UntilPolling(t, 200*time.Millisecond, arm.name+" to owe no document a block index", func() (withOutput[string], bool) {
		owed := arm.count(t, owedRead)
		return readWith(fmt.Sprintf("%d still owed", owed), arm.server.Output), owed == 0
	})
}

const costLeaseWait = 5 * time.Minute

func costHoldPasses(t *testing.T, arm *costArm) func() {
	t.Helper()
	return holdPassLeases(t, arm.pool, arm.name, costLeaseWait, arm.server.Output.String)
}

func (a *costArm) vacuumAnalyze(t *testing.T) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), a.pool, "vacuum (analyze)"); err != nil {
		t.Fatalf("%s: vacuum and analyze the corpus: %v", a.name, err)
	}
}

const (
	readCostProject          = "RCOST"
	readCostHistoryShape     = "a person with 50,000 rows of unrelated history"
	readCostHistoryRows      = 50_000
	readCostHistoryDocuments = 7
	readCostHistoryBlocks    = 7_143
	readCostPersonComments   = 200
	readCostHistoryNesting   = 8
	readCostOther            = "mallory"
)

func seedReadCostHistory(t *testing.T, arm *costArm) string {
	t.Helper()
	issue := createCostIssue(t, arm, readCostProject, "The person read against 50,000 rows of other history")
	targets := costPointerTargets(t, arm, issue, "history-targets.md", costPointerCount(readCostHistoryBlocks))
	for index := range readCostHistoryDocuments {
		costUploadDocumentAs(t, arm, readCostOther, issue, fmt.Sprintf("history%d.md", index),
			costDocumentText(readCostHistoryBlocks, targets, index))
	}
	costUploadDocumentAs(t, arm, costLogin, issue, "person.md",
		"# The document of the person's own shape\n\nA paragraph the person's own page hangs beside.\n")
	for index := range readCostPersonComments {
		body, err := json.Marshal(map[string]any{
			"body": fmt.Sprintf("Comment %d of the person whose page this shape reads.", index),
		})
		if err != nil {
			t.Fatalf("encode the person's comment: %v", err)
		}
		arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(body), http.StatusCreated)
	}
	return issue
}

func costUploadDocumentAs(t *testing.T, arm *costArm, login, issue, name, content string) string {
	t.Helper()
	body := arm.server.documentUpload(t, issue, name, content, login)
	answer := arm.server.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, asUser(login))
	if answer.status != http.StatusCreated {
		t.Fatalf("%s: upload %s as %s: status %d: %s", arm.name, name, login, answer.status, answer.body)
	}
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("%s: upload %s as %s: %v: %s", arm.name, name, login, err, answer.body)
	}
	return created.Artifact.ID
}

const costPointersPerThousand = 40

func costPointerCount(blocks int) int {
	return blocks * costPointersPerThousand / 1000
}

func createCostIssue(t *testing.T, arm *costArm, project, title string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"project": project, "title": title, "force": true,
		"spec": "# " + title + "\n\nThe corpus of one cost measurement hangs under this issue.\n",
	})
	if err != nil {
		t.Fatalf("encode the issue: %v", err)
	}
	created := arm.server.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("%s: create the issue %q: %v: %s", arm.name, title, err, created)
	}
	return issue.Key
}

type costBlock struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

func costBlocksOf(t *testing.T, arm *costArm, artifact string) []costBlock {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/artifacts/"+artifact+"/blocks", "", http.StatusOK)
	var blocks []costBlock
	if err := json.Unmarshal(read, &blocks); err != nil {
		t.Fatalf("%s: read the blocks of %s: %v: %s", arm.name, artifact, err, read)
	}
	return blocks
}

func costPointerTargets(t *testing.T, arm *costArm, issue, name string, want int) []string {
	t.Helper()
	var text strings.Builder
	text.WriteString("# The blocks this corpus points at\n\n")
	for index := range want {
		fmt.Fprintf(&text, "Target paragraph %d of this document.\n\n", index)
	}
	artifact := costUploadDocumentAs(t, arm, costLogin, issue, name, text.String())
	address := costDocumentAddress(t, arm, artifact)
	targets := []string{}
	for _, block := range costBlocksOf(t, arm, artifact) {
		if block.Type != "paragraph" {
			continue
		}
		targets = append(targets, address+"#b-"+block.ID)
	}
	if len(targets) < want {
		t.Fatalf("%s: %s holds %d paragraph(s) to point at, want %d", arm.name, name, len(targets), want)
	}
	return targets[:want]
}

func costDocumentAddress(t *testing.T, arm *costArm, artifact string) string {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/artifacts/"+artifact, "", http.StatusOK)
	var answer struct {
		IssueKey *string `json:"issue_key"`
		Slug     string  `json:"slug"`
		Kind     string  `json:"kind"`
		Primary  bool    `json:"primary"`
	}
	if err := json.Unmarshal(read, &answer); err != nil || answer.IssueKey == nil || answer.Slug == "" {
		t.Fatalf("%s: read the address of %s: %v: %s", arm.name, artifact, err, read)
	}
	if answer.Primary && answer.Kind == "doc" {
		return "dispatch://" + *answer.IssueKey + "/spec"
	}
	return "dispatch://" + *answer.IssueKey + "/artifact/" + answer.Slug
}

func costDocumentText(blocks int, targets []string, revision int) string {
	var text strings.Builder
	text.WriteString("# The document this run measures\n\n")
	for level := range readCostHistoryNesting {
		text.WriteString(strings.Repeat("  ", level))
		fmt.Fprintf(&text, "- nesting level %d\n", level+1)
	}
	text.WriteString("\nThe blocks below are the body of this document.\n\n")
	items := blocks - 3 - 2*readCostHistoryNesting
	pointers := costPointerCount(blocks)
	every := items / pointers
	written := 0
	for index := range items {
		if index%every == 0 && written < pointers {
			fmt.Fprintf(&text, "- item %d of revision %d points at %s\n", index, revision, targets[written%len(targets)])
			written++
			continue
		}
		fmt.Fprintf(&text, "- item %d of revision %d\n", index, revision)
	}
	return text.String()
}
