//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const sessionsProxyKey = "legion-e2e-the-counting-proxy-holds-the-key"

type sessionsModelProxy struct {
	url   string
	calls atomic.Int64
}

func newSessionsModelProxy(t *testing.T, gateway, keyFile string) *sessionsModelProxy {
	t.Helper()
	target, err := url.Parse(gateway)
	if err != nil {
		t.Fatalf("ANTHROPIC_BASE_URL is no URL: %v", err)
	}
	p := &sessionsModelProxy{}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.FlushInterval = -1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key, err := modelKey(keyFile)
		if err != nil {
			http.Error(w, "the counting proxy forwards no request without the model key: "+err.Error(), http.StatusBadGateway)
			return
		}
		if req.Header.Get("X-Api-Key") == sessionsProxyKey {
			req.Header.Set("X-Api-Key", key)
		}
		switch req.Header.Get("Authorization") {
		case sessionsProxyKey:
			req.Header.Set("Authorization", key)
		case "Bearer " + sessionsProxyKey:
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/messages") {
			p.calls.Add(1)
		}
		req.Host = target.Host
		forward.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *sessionsModelProxy) count() int64 { return p.calls.Load() }

func startSessionsNATS(t *testing.T, logs string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./internal/testnats/cmd/natsd")
	output := &syncBuffer{}
	command := exec.Command(binary, "-p", "-1", "-js", "-sd", t.TempDir())
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	command.Stdout, command.Stderr = sessionsLog(t, logs, "natsd.log", output), sessionsLog(t, logs, "natsd.log", output)
	startSessionsProcess(t, "natsd", command)
	listening := regexp.MustCompile(`Listening for client connections on (\S+:\d+)`)
	var address string
	sessionsAwait(t, "natsd to listen", 30*time.Second, func() bool {
		if match := listening.FindStringSubmatch(output.String()); match != nil {
			address = match[1]
			return true
		}
		return false
	})
	return "nats://" + address
}

func startSessionsListener(t *testing.T, logs, natsURL string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	held, port := heldSocket(t)
	command := exec.Command(binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=approved-version-news", "NATS_URLS=" + natsURL,
	}
	command.ExtraFiles = []*os.File{held}
	log := sessionsLog(t, logs, "listener.log", nil)
	command.Stdout, command.Stderr = log, log
	startSessionsProcess(t, "the Envoy listener", command)
	_ = held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	sessionsAwait(t, "the Envoy listener's /healthz to answer healthy", 90*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}

func sessionsLog(t *testing.T, logs, name string, also io.Writer) io.Writer {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(logs, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { file.Close() })
	if also == nil {
		return file
	}
	return io.MultiWriter(file, also)
}

func startSessionsProcess(t *testing.T, what string, command *exec.Cmd) {
	t.Helper()
	if err := command.Start(); err != nil {
		t.Fatalf("start %s: %v", what, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-exited
		}
	})
}

func sessionsAwait(t *testing.T, what string, within time.Duration, ready func() bool) {
	t.Helper()
	if !testwait.Holds(within, 250*time.Millisecond, ready) {
		t.Fatalf("waited %s for %s", within, what)
	}
}

func (r *sessionsRun) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	gated := len(r.cfg.Gates.Design) > 0
	if gated {
		for _, member := range r.members {
			if member.spec != "" {
				r.approve(member.spec, 1)
			}
		}
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	one := 1
	var starts map[claim.Token]record.SuperviseRequest
	var differences []string
	var firstPhase map[string][]string
	if err := store.TransactScoped(ctx, r.st.Pool(), "the version news sessions' seed", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		starts, differences, firstPhase = map[claim.Token]record.SuperviseRequest{}, nil, map[string][]string{}
		r.pulls = map[int]versionNewsPull{}
		issues := make([]record.Issue, len(r.members))
		for i, member := range r.members {
			var listed struct {
				Rank    string `json:"rank"`
				LastSeq int64  `json:"last_seq"`
			}
			r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+member.key, nil, http.StatusOK, &listed)
			status := sessionsStatus(member.phase)
			issue := record.Issue{
				Key: member.key, Repo: r.repo, DefaultBranch: "main", GitHubRepo: r.repo, Tree: member.tree, Project: r.cfg.Project,
				Title: "Approved version news sessions", Phase: member.phase, Generation: 1, Status: status,
				DispatchStatus: status, Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
			}
			if member.parent != "" {
				parent := member.parent
				issue.Parent = &parent
			}
			issues[i] = issue
			if _, err := seedIssueAt(ctx, tx, r.records, issue, seededPhase(member.phase, member.roles)); err != nil {
				return err
			}
			if member.phase != phase.Admitted {
				number++
				pr := record.PullRequest{
					State: record.PullRequestOpen, Issue: member.key, Repo: r.repo, Number: int(number), Branch: "legion/" + member.key,
					HeadSHA: versionNewsHead(member.key), Base: "main", Failing: []string{},
				}
				if err := r.records.PutPullRequest(ctx, tx, pr); err != nil {
					return err
				}
				if reviewerLaunchedFrom(member.phase) {
					r.pulls[pr.Number] = versionNewsPull{key: member.key, head: pr.HeadSHA}
				}
			}
			if err := r.admit(ctx, tx, member.key); err != nil {
				return err
			}
		}
		for i, member := range r.members {
			if !gated || member.spec == "" {
				continue
			}
			path, err := toldAtFirstOpening(ctx, tx, engine, issues[i], member.spec)
			if err != nil {
				return err
			}
			if err := r.records.PutGate(ctx, tx, record.DesignGate{
				Issue: member.key, Step: record.DesignStepSpec, ArtifactID: member.spec, LatestVersion: 1, ApprovedVersion: &one, EverOpened: true,
			}); err != nil {
				return err
			}
			differs, err := seedArchitectTold(ctx, tx, member.key, path)
			if err != nil {
				return err
			}
			if differs != "" {
				differences = append(differences, differs)
			}
		}
		for i, member := range r.members {
			var before int64
			if member.ownArchitect() {
				if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&before); err != nil {
					return err
				}
			}
			if err := startRoles(ctx, tx, r.records, engine, issues[i], member.roles); err != nil {
				return err
			}
			for _, role := range member.roles {
				start, err := takeStart(ctx, tx, member.key, role)
				if err != nil {
					return err
				}
				starts[r.token(member, role)] = start
			}
			if member.ownArchitect() {
				taken, err := takeFirstPhase(ctx, tx, member.key, before)
				if err != nil {
					return err
				}
				firstPhase[member.key] = taken
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the trees through the daemon's start path: %v", err)
	}
	if len(differences) > 0 {
		t.Fatalf("setup: %s", strings.Join(differences, "; "))
	}
	for _, member := range r.members {
		if member.parent == "" {
			if _, err := r.st.OpenTreeLifecycle(ctx, r.project, member.key, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of %s: %v", member.key, err)
			}
		}
	}
	for _, member := range r.members {
		for _, role := range member.roles {
			r.seedClaim(ctx, member, role, starts[r.token(member, role)])
		}
		if taken, ok := firstPhase[member.key]; ok {
			r.note("%s's first phase start, which started its own architect, also queued %s, which the daemon before the boot ran: "+
				"the seed took them off the outbox", member.key, strings.Join(taken, ", "))
		}
		if gated && member.spec != "" {
			r.note("%s's architect took %s at its tree's first opening, in a row written by hand and the same as the row that opening writes",
				member.key, sessionsArchitectTook)
		}
	}
}

const sessionsArchitectTook = `{"spec": 1}`

func seedArchitectTold(ctx context.Context, tx pgx.Tx, root string, path versionNewsTold) (string, error) {
	differs, err := seedToldRow(ctx, tx, root, "architect", sessionsArchitectTook, "the architect's told row of "+root, path)
	if err != nil {
		return "", err
	}
	if len(differs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("the architect's row of the told record of %s: %s, where the start path writes the row at its tree's first opening, "+
		"at version 1 of its spec", root, strings.Join(differs, ", ")), nil
}

func toldAtFirstOpening(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, root record.Issue, spec string) (versionNewsTold, error) {
	return toldInSavepoint(ctx, tx, "the architect's told row of "+root.Key+" at its first opening", func(probe pgx.Tx) (versionNewsTold, error) {
		fact := engine.OpenFact(ctx)
		if _, err := engine.Apply(fact, probe, intake.GateRegistered{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: spec,
			Version: 1, DispatchVersion: 1, ApprovedVersion: 1}); err != nil {
			return versionNewsTold{}, fmt.Errorf("register version 1 of the spec of %s, approved: %w", root.Key, err)
		}
		if err := engine.SettleFact(fact, probe); err != nil {
			return versionNewsTold{}, fmt.Errorf("settle the registration of version 1 of the spec of %s: %w", root.Key, err)
		}
		return heldTold(ctx, probe, root.Key, "architect")
	})
}

func takeStart(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) (record.SuperviseRequest, error) {
	rows, err := tx.Query(ctx, `delete from outbox where kind = $1 and issue = $2 and payload->>'op' = 'start' and payload->>'role' = $3
		returning id, payload`, string(record.OutboxKindSupervise), issue, string(role))
	if err != nil {
		return record.SuperviseRequest{}, fmt.Errorf("take the start of the %s of %s off the outbox: %w", role, issue, err)
	}
	taken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var payload []byte
		taken := record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: issue}
		err := row.Scan(&taken.ID, &payload)
		taken.Payload = payload
		return taken, err
	})
	if err != nil {
		return record.SuperviseRequest{}, fmt.Errorf("take the start of the %s of %s off the outbox: %w", role, issue, err)
	}
	if len(taken) != 1 {
		return record.SuperviseRequest{}, fmt.Errorf("the daemon's start path queued %d starts of the %s of %s, where it queues one", len(taken), role, issue)
	}
	payload, err := record.DecodeOutboxPayload(taken[0])
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		return record.SuperviseRequest{}, fmt.Errorf("the start of the %s of %s decoded as %T", role, issue, payload)
	}
	return start, nil
}

func takeFirstPhase(ctx context.Context, tx pgx.Tx, issue string, after int64) ([]string, error) {
	rows, err := tx.Query(ctx, `with taken as (delete from outbox where issue = $1 and id > $2 returning id, kind, payload)
		select kind, coalesce(payload->>'op', ''), coalesce(payload->>'role', ''), coalesce(payload->>'kind', '') from taken order by id`,
		issue, after)
	if err != nil {
		return nil, fmt.Errorf("take the rest of the first phase start of %s off the outbox: %w", issue, err)
	}
	taken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var kind, op, role, notice string
		if err := row.Scan(&kind, &op, &role, &notice); err != nil {
			return "", err
		}
		switch {
		case kind == string(record.OutboxKindSupervise):
			return fmt.Sprintf("the %s of its %s", op, role), nil
		case kind == string(record.OutboxKindNotice):
			return fmt.Sprintf("a %s notice", notice), nil
		}
		return "a row of kind " + kind, nil
	})
	if err != nil {
		return nil, fmt.Errorf("take the rest of the first phase start of %s off the outbox: %w", issue, err)
	}
	return taken, nil
}

func (r *sessionsRun) seedClaim(ctx context.Context, member *sessionsMember, role claim.Role, start record.SuperviseRequest) {
	t := r.t
	t.Helper()
	token := r.token(member, role)
	r.launchable[token] = true
	now := time.Now()
	task, roundNamed := member.tasks[role], false
	if note := member.notes[role]; note != "" {
		noted, ok := sessionsNoteBeforeRound(start.Task, note)
		if !ok || !start.RoundNamed {
			t.Fatalf("setup: the start of the %s of %s carries no review round's two sentences to put the step's note before: %q", role, member.key, start.Task)
		}
		task, roundNamed = noted, true
	}
	seeded := supervise.Claim{
		Token: token, Project: r.project, Tree: member.tree, Issue: member.key, Role: role, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}
	switch {
	case start.Entry == 0 && task != "":
		t.Fatalf("setup: the step gives the %s of %s a start task, where its start raised no entry to hold it at", role, member.key)
	case start.Entry > 0:
		seeded.ServingGeneration, seeded.GivenEntry = 1, start.Entry
		seeded.Handshake = supervise.EntryHandshake{Entry: start.Entry, Generation: start.Generation, QueuedAt: now}
		if task == "" {
			seeded.ServedEntry, seeded.Handshake.ConfirmedAt = start.Entry, now
		}
	}
	if _, err := r.st.AdmitClaim(ctx, seeded); err != nil {
		t.Fatalf("record the %s's unfinished launch on %s: %v", role, member.key, err)
	}
	if task == "" {
		return
	}
	if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
		ID: "seeded-start-" + randomSuffix(t), Task: task, Generation: start.Generation, Phase: start.Phase, Entry: start.Entry, QueuedAt: now,
		RoundNamed: roundNamed,
	}); err != nil {
		t.Fatalf("record the start task of %s: %v", token, err)
	}
}

func (r *sessionsRun) standAtTheirEntries() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var trees []string
	stood := map[string][]string{}
	for _, member := range r.members {
		if !slices.Contains(trees, member.tree) {
			trees = append(trees, member.tree)
		}
		for _, role := range member.roles {
			token := r.token(member, role)
			name := fmt.Sprintf("the %s of %s", role, member.key)
			entry, given, err := claimEntries(ctx, r.st.Pool(), member.key, role, token)
			if err != nil {
				t.Fatalf("setup: read the entries of %s: %v", name, err)
			}
			refusal := entryRefusal(name, entry, given)
			if role == claim.RoleArchitect && member.ownArchitect() {
				refusal = plainStartRefusal(name, entry, given)
			}
			if refusal != "" {
				t.Fatalf("setup: %s", refusal)
			}
			var held *int64
			if err := r.st.Pool().QueryRow(ctx, `select (select entry from pending_task_deliveries where claim_token = $1)`,
				string(token)).Scan(&held); err != nil {
				t.Fatalf("setup: read the task %s holds: %v", name, err)
			}
			holds := "its start's task taken before the boot"
			if entry == 0 {
				holds = "holding no task, as its plain start gives none"
			}
			if held != nil {
				if *held != entry {
					t.Fatalf("setup: %s holds its start task at entry %d, where the daemon's start path raised entry %d for it", name, *held, entry)
				}
				holds = "holding its start task at that entry"
			}
			stood[member.tree] = append(stood[member.tree], fmt.Sprintf("the %s of %s at entry %d, %s", role, member.key, entry, holds))
		}
	}
	for _, tree := range trees {
		r.note("tree %s as the daemon's start path left it, each claim given its entry: %s", tree, strings.Join(stood[tree], "; "))
	}
}

func plainStartRefusal(name string, entry, given int64) string {
	if entry == 0 && given == 0 {
		return ""
	}
	return fmt.Sprintf("%s stands at entry %d of its phases row and was given entry %d, where the plain start of a child's own architect, "+
		"which its first phase start queues, raises no entry and gives none", name, entry, given)
}

func (r *sessionsRun) boot() {
	t := r.t
	t.Helper()
	r.seed()
	r.standAtTheirEntries()
	r.daemon = newRecordingLog(r.log())
	launches := &sessionsRuntime{localRuntime: r.rt, launchable: r.launchable}
	if r.arm == sessionsBase {
		launches.base = r.s.base
	}
	o := r.rt.daemonOverrides(launches)
	o.workflowTokens = &workflowTokenRecorder{}
	if o.githubAPI == "" {
		o.githubAPI = versionNewsGitHub(t, r.pulls)
	}
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.daemon))
	r.deadline = time.Now().Add(sessionsRunBound)
	for _, member := range r.members {
		for _, role := range member.roles {
			r.awaitReady(r.token(member, role))
		}
	}
}

type sessionsRuntime struct {
	*localRuntime
	launchable map[claim.Token]bool
	base       string
}

func (g *sessionsRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if !g.launchable[spec.Claim] {
		return runtime.Locator{}, fmt.Errorf("spawn %s: this proof starts only the sessions its run seeded", spec.Claim)
	}
	if err := g.useBasePrompt(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return g.localRuntime.Spawn(ctx, spec)
}

func (g *sessionsRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if !g.launchable[spec.Claim] {
		return runtime.Locator{}, fmt.Errorf("resume %s: this proof starts only the sessions its run seeded", spec.Claim)
	}
	if err := g.useBasePrompt(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return g.localRuntime.Resume(ctx, prev, spec)
}

func (g *sessionsRuntime) useBasePrompt(spec *runtime.SpawnSpec) error {
	if g.base == "" {
		return nil
	}
	key := composedRole{spec.Role, claim.IsTreeArchitect(spec.Role, spec.Issue, spec.Tree)}
	paths, err := sessionsPromptPaths(g.base, key)
	if err != nil {
		return err
	}
	spec.Prompt.RolePromptPaths = paths
	return nil
}
