//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	directReviewLegacyCommit    = "d55e163e8f3736e6f4a9f30705dbfca655962784"
	directReviewCandidateCommit = "318ddd70e4a55c5cce33acc1fb2e7f5702215a92"
	directReviewRepository      = "acme/widgets"
	directReviewRepositoryNode  = "R_301"
	directReviewPullNode        = "PR_420"
	directReviewOriginalActor   = "U_original_reviewer"
	directReviewAppActor        = "BOT_review_app"
	directReviewReviewerToken   = "ghs_original_reviewer_fixture"
	directReviewHead            = "2222222222222222222222222222222222222222"
	directReviewSession         = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	directReviewBoot            = "direct-review-original-launch"
	directReviewBody            = "Reviewed the assigned commit."
)

type directReviewBuild struct {
	legion, commit, digest, cliDigest string
}

func identifiedDirectReviewBuild(t *testing.T, legion, commit string) directReviewBuild {
	t.Helper()
	if !filepath.IsAbs(legion) || filepath.Base(legion) != "legion" || len(commit) != 40 {
		t.Fatalf("expected an absolute installed legion path and a full source commit, got %q %q", legion, commit)
	}
	b := directReviewBuild{legion: legion, commit: commit}
	for _, name := range []string{"legion", "legiond"} {
		path := filepath.Join(filepath.Dir(legion), name)
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			t.Fatalf("read installed %s: %v", path, err)
		}
		settings := map[string]string{}
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		if settings["vcs.revision"] == "" && settings["vcs.modified"] == "" {
			out, err := exec.CommandContext(t.Context(), path, "version").Output()
			line, _, _ := strings.Cut(string(out), "\n")
			if err != nil || !strings.HasSuffix(line, " commit "+commit) {
				t.Fatalf("installed %s has no linked release commit %s: %q, %v", path, commit, line, err)
			}
		} else if settings["vcs.revision"] != commit || settings["vcs.modified"] != "false" {
			t.Fatalf("installed %s has revision %q, modified %q, want clean build of %s", path, settings["vcs.revision"], settings["vcs.modified"], commit)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		_, err = io.Copy(hash, file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		digest := hex.EncodeToString(hash.Sum(nil))
		if name == "legiond" {
			b.digest = digest
		} else {
			b.cliDigest = digest
		}
		t.Logf("installed %s commit=%s sha256=%s", name, commit, digest)
	}
	return b
}

type directReviewProvider struct {
	t                   *testing.T
	mu                  sync.Mutex
	state               []directReviewObserved
	directAttempts      int
	targetReads         int
	loseReply, conflict bool
	loseLegacyReply     bool
	sharedActor         bool
}

type directReviewObserved struct {
	ID         int64  `json:"id"`
	Repository string `json:"repository"`
	Pull       string `json:"pull"`
	Actor      string `json:"actor"`
	Head       string `json:"commit_id"`
	Body       string `json:"body"`
	Event      string `json:"event"`
	Channel    string `json:"channel"`
	At         string `json:"submitted_at"`
}

func (p *directReviewProvider) answer(w http.ResponseWriter, r *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	authorized := strings.EqualFold(scheme, "bearer") || strings.EqualFold(scheme, "token")
	direct := authorized && token == directReviewReviewerToken
	app := authorized && token == "ghs_review_fixture"
	reviewer := directReviewOriginalActor
	if p.sharedActor {
		reviewer = directReviewAppActor
	}
	writeJSON := func(value any) {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			p.t.Error(err)
		}
	}
	publicReview := func(obs directReviewObserved) map[string]any {
		login := "legion-review[bot]"
		if obs.Actor == directReviewOriginalActor {
			login = "original-reviewer"
		}
		return map[string]any{"id": obs.ID, "user": map[string]string{"login": login}, "body": obs.Body,
			"state": directReviewState(obs.Event), "commit_id": obs.Head, "submitted_at": obs.At}
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/acme/widgets/pulls/42":
		repo := map[string]any{"id": 301, "node_id": directReviewRepositoryNode, "full_name": directReviewRepository}
		writeJSON(map[string]any{"id": 420, "node_id": directReviewPullNode, "number": 42, "state": "open",
			"head": map[string]any{"sha": directReviewHead, "repo": repo}, "base": map[string]any{"ref": "main", "repo": repo}})
	case "GET /repos/acme/widgets/branches/main/protection/required_pull_request_reviews":
		writeJSON(map[string]int{"required_approving_review_count": 1})
	case "GET /repos/acme/widgets/pulls/42/reviews":
		listed := make([]map[string]any, 0, len(p.state))
		for _, obs := range p.state {
			listed = append(listed, publicReview(obs))
		}
		writeJSON(listed)
	case "POST /repos/acme/widgets/pulls/42/reviews":
		var obs directReviewObserved
		if err := json.NewDecoder(r.Body).Decode(&obs); err != nil || !app || obs.Head != directReviewHead {
			p.t.Errorf("unexpected daemon review: event=%q head=%q app=%t error=%v", obs.Event, obs.Head, app, err)
			http.Error(w, "not a review of the assigned commit", http.StatusForbidden)
			return true
		}
		obs = p.record(obs, directReviewAppActor, "daemon")
		if p.loseLegacyReply {
			dropDirectReviewReply(p.t, w)
			return true
		}
		w.WriteHeader(http.StatusCreated)
		writeJSON(publicReview(obs))
	case "POST /graphql":
		var call struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			p.t.Error(err)
			http.Error(w, "bad GraphQL request", http.StatusBadRequest)
			return true
		}
		actor, login := directReviewAppActor, "legion-review[bot]"
		if direct {
			actor = reviewer
			if reviewer == directReviewOriginalActor {
				login = "original-reviewer"
			}
		} else if !app {
			actor, login = "BOT_implement_app", "legion-implement[bot]"
		}
		viewer := map[string]string{"id": actor, "login": login}
		if strings.Contains(call.Query, "addPullRequestReview") {
			p.directAttempts++
			if !direct || call.Variables["pull"] != directReviewPullNode || call.Variables["head"] != directReviewHead ||
				!strings.Contains(call.Query, "event:APPROVE") || p.conflict {
				http.Error(w, "reviewer or immutable target does not match", http.StatusForbidden)
				return true
			}
			obs := p.record(directReviewObserved{Body: call.Variables["body"], Head: call.Variables["head"], Event: "APPROVE"}, reviewer, "direct")
			if p.loseReply {
				dropDirectReviewReply(p.t, w)
				return true
			}
			writeJSON(map[string]any{"data": map[string]any{"addPullRequestReview": map[string]any{"pullRequestReview": map[string]any{"id": fmt.Sprint(obs.ID), "state": "APPROVED"}}}})
			return true
		}
		if call.Variables["pull"] == "" {
			writeJSON(map[string]any{"data": map[string]any{"viewer": viewer, "repository": nil}})
			return true
		}
		if direct {
			p.targetReads++
		}
		if call.Variables["pull"] != directReviewPullNode {
			p.t.Errorf("provider read used pull %q, want %q", call.Variables["pull"], directReviewPullNode)
			http.Error(w, "unknown pull", http.StatusNotFound)
			return true
		}
		listed := make([]map[string]any, 0, len(p.state))
		for _, obs := range p.state {
			listed = append(listed, map[string]any{"fullDatabaseId": fmt.Sprint(obs.ID), "author": map[string]string{"id": obs.Actor},
				"commit": map[string]string{"oid": obs.Head}, "state": directReviewState(obs.Event), "body": obs.Body,
				"submittedAt": obs.At, "comments": map[string]int{"totalCount": 0}})
		}
		node := directReviewPullNode
		if p.conflict {
			node = "PR_replacement"
		}
		writeJSON(map[string]any{"data": map[string]any{"viewer": viewer, "node": map[string]any{"id": node, "number": 42, "headRefOid": directReviewHead, "state": "OPEN",
			"repository": map[string]string{"id": directReviewRepositoryNode}, "reviews": map[string]any{"nodes": listed, "pageInfo": map[string]bool{"hasNextPage": false}}}}})
	default:
		return false
	}
	return true
}

func dropDirectReviewReply(t *testing.T, w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	_ = conn.Close()
}

func directReviewState(event string) string {
	switch event {
	case "APPROVE":
		return "APPROVED"
	case "COMMENT":
		return "COMMENTED"
	case "REQUEST_CHANGES":
		return "CHANGES_REQUESTED"
	default:
		return "UNKNOWN"
	}
}

func (p *directReviewProvider) record(obs directReviewObserved, actor, channel string) directReviewObserved {
	obs.ID, obs.Repository, obs.Pull = int64(4201+len(p.state)), directReviewRepositoryNode, directReviewPullNode
	obs.Actor, obs.Channel, obs.At = actor, channel, time.Now().UTC().Format(time.RFC3339Nano)
	p.state = append(p.state, obs)
	return obs
}

func (p *directReviewProvider) approvals() (direct, daemon int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, obs := range p.state {
		if obs.Event != "APPROVE" {
			continue
		}
		if obs.Channel == "direct" {
			direct++
		} else {
			daemon++
		}
	}
	return direct, daemon
}

type directReviewClient struct {
	family, version string
}

func (c directReviewClient) String() string { return c.family + "-" + c.version }

type directReviewAnswer struct {
	Present bool   `json:"present"`
	Text    string `json:"text"`
	Error   bool   `json:"error"`
	receipt struct {
		ReviewID int64
		Head     string
	}
}

func (c directReviewClient) call(t *testing.T, r *directReviewProcessRig, artifacts, scripts, operation, event, body string) (directReviewAnswer, int, string) {
	t.Helper()
	base, err := url.Parse(r.base)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.home, "reviewer")
	config := filepath.Join(dir, "claude")
	transcript := filepath.Join(config, "projects", "-fixture", directReviewSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if file, err := os.OpenFile(transcript, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
		_ = file.Close()
	} else if !os.IsExist(err) {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var status int
	var wire string
	var receiptBody []byte
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path == "/legion/v1/reviews/submit" {
			mu.Lock()
			defer mu.Unlock()
			status = resp.StatusCode
			wire = resp.Request.Header.Get("Legion-Plugin-Contract")
			if status == http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					return err
				}
				receiptBody = body
				resp.Body = io.NopCloser(bytes.NewReader(body))
			}
		}
		return nil
	}
	driverDaemon := httptest.NewServer(proxy)
	defer driverDaemon.Close()
	issue := r.project + "-208"
	env := map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": dir, "LEGION_DAEMON_URL": driverDaemon.URL, "LEGION_PROJECT": strings.ToLower(r.project),
		"LEGION_TREE": issue, "LEGION_ISSUE": issue, "LEGION_ROLE": "reviewer", "LEGION_WORKSPACE": dir, "LEGION_STATE_DIR": r.stateDir,
		"LEGION_GENERATION": "1", "LEGION_BOOT_TOKEN": directReviewBoot, "ENVOY_URL": r.envoy, "ENVOY_NATS_URL": r.broker,
		"CLAUDE_CODE_SESSION_ID": directReviewSession, "CLAUDE_CONFIG_DIR": config, "CLAUDE_PLUGIN_DATA": filepath.Join(dir, "plugin-data"),
		"DIRECT_REVIEW_PI_SESSION_ID": directReviewSession, "DIRECT_REVIEW_PI_SESSION_FILE": transcript,
	}
	environment, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	environmentFile := filepath.Join(dir, "environment.json")
	if err := os.WriteFile(environmentFile, environment, 0600); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]any{"op": operation, "event": event, "body": body, "head": directReviewHead,
		"pull_request": map[string]any{"repo": directReviewRepository, "number": 42}})
	if err != nil {
		t.Fatal(err)
	}
	entry := "direct-review-pi-client.ts"
	if c.family == "claude-envoy" {
		entry = "direct-review-claude-client.ts"
	}
	pkg := filepath.Join(artifacts, c.String(), "package")
	manifest, err := os.ReadFile(filepath.Join(pkg, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var installed struct{ Name, Version string }
	if err := json.Unmarshal(manifest, &installed); err != nil || installed.Name != "@sjawhar/"+c.family || installed.Version != c.version {
		t.Fatalf("installed plugin at %s has identity %+v, want %s: %v", pkg, installed, c, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bun", filepath.Join(scripts, entry), pkg, environmentFile, string(args))
	cmd.Dir = dir
	cmd.Env = fixtureenv.Isolated(dir)
	output, err := cmd.Output()
	if err != nil {
		if failed, ok := err.(*exec.ExitError); ok {
			t.Fatalf("installed %s driver failed: %v\n%s\n%s", c, err, output, failed.Stderr)
		}
		t.Fatal(err)
	}
	var answer directReviewAnswer
	if err := json.Unmarshal(output, &answer); err != nil {
		t.Fatalf("decode %s output %q: %v", c, output, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if status == http.StatusOK {
		if err := json.Unmarshal(receiptBody, &answer.receipt); err != nil {
			t.Fatalf("read review receipt from %s: %v", c, err)
		}
	}
	t.Logf("installed client=%s contract=%q HTTP=%d tool error=%t text=%q", c, wire, status, answer.Error, answer.Text)
	return answer, status, wire
}

func seedDirectReview(t *testing.T, r *directReviewProcessRig, immutable bool) {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Pool().UseProject(r.project)
	issue := r.project + "-208"
	project := strings.ToLower(r.project)
	reviewer, err := claim.NewToken(project, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	locator, err := json.Marshal(r.idlePane(reviewer, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,repo,github_repo,default_branch,title,phase,status,dispatch_status,rank,last_dispatch_seq,generation,tree_generation)
		values ($1,$1,$2,$3,$3,'main','Direct approval fixture','reviewing','in_progress','in_progress','a',0,1,1)`, issue, r.project, directReviewRepository); err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(ctx, st.Pool(), "seed the exact earlier review assignment and launch", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project,tree,epoch,authority) values ($1,$2,1,'workflow')`, project, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into slots (issue,index,admitted_at) values ($1,1,now())`, issue); err != nil {
			return err
		}
		if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: directReviewRepository,
			Number: 42, Branch: claim.IssueBranch(issue), Base: "main", State: record.PullRequestOpen, HeadSHA: directReviewHead}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,session,session_file,state,boot_token_hash,serving_generation,served_entry,given_entry,review_launch_head,review_launch_generation,locator,launch_failures,prompt_failures,prompt_retires,uncertain_streak,tree_epoch)
			values ($1,$2,$3,$3,'reviewer',1,$4,'','idle',$5,1,1,1,$6,1,$7,0,0,0,0,1)`, reviewer, project, issue, directReviewSession,
			supervise.HashBootToken(directReviewBoot), directReviewHead, locator); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claim_launches (claim,generation) values ($1,1)`, reviewer); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
			values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, issue, reviewer,
			claim.IssueBranch(issue), directReviewRepository, directReviewHead); err != nil {
			return err
		}
		if immutable {
			return record.NewStore().PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1,
				OwnPullRequest: 42, Repo: directReviewRepository, Number: 42, Head: directReviewHead, AssignedBy: string(architect), AssignedAt: time.Now().UTC(),
				RepositoryNode: directReviewRepositoryNode, PullRequestNode: directReviewPullNode})
		}
		_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
			values ($1,1,1,42,$2,42,$3,$4,now())`, issue, directReviewRepository, directReviewHead, architect)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func installDirectReviewCLI(t *testing.T, r *directReviewProcessRig, legion string) {
	t.Helper()
	dir := filepath.Join(r.home, "reviewer")
	owners := filepath.Join(dir, "owners")
	config := ghconfig.Dir(owners, "acme")
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{ghconfig.ConfigFile: ghconfig.Config, ghconfig.HostsFile: ghconfig.Hosts(directReviewReviewerToken)} {
		if err := os.WriteFile(filepath.Join(config, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legion)+" gh \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func followDirectReview(t *testing.T, r *directReviewProcessRig, command string) ([]byte, error) {
	t.Helper()
	dir := filepath.Join(r.home, "reviewer")
	owners := filepath.Join(dir, "owners")
	config := ghconfig.Dir(owners, "acme")
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(fixtureenv.Isolated(dir), "PATH="+dir+":"+os.Getenv("PATH"), "LEGION_GH_PATH="+gh,
		"GH_CONFIG_DIR="+config, "LEGION_GH_OWNERS_DIR="+owners, "HTTPS_PROXY="+r.proxy, "SSL_CERT_FILE="+r.ca)
	return cmd.CombinedOutput()
}

func directReviewInstructions(t *testing.T, answer directReviewAnswer, status int) string {
	t.Helper()
	if !answer.Present || !answer.Error || status != http.StatusConflict {
		t.Fatalf("valid installed legacy tool got HTTP %d and %+v, want a refusal with recovery instructions", status, answer)
	}
	_, command, ok := strings.Cut(answer.Text, "gh approve-direct ")
	if !ok || !strings.Contains(command, directReviewRepositoryNode) || !strings.Contains(command, directReviewPullNode) || !strings.Contains(command, directReviewHead) {
		t.Fatalf("installed legacy client did not show a command for the original pull and commit: %q", answer.Text)
	}
	return "gh approve-direct " + command
}

func requireDirectReviewReceipt(t *testing.T, answer directReviewAnswer, status int, review int64) {
	t.Helper()
	if !answer.Present || answer.Error || status != http.StatusOK || answer.receipt.ReviewID != review || answer.receipt.Head != directReviewHead {
		t.Fatalf("installed client received HTTP %d and %+v, want review %d at %s", status, answer, review, directReviewHead)
	}
}

func requireApprovalWrites(t *testing.T, provider *directReviewProvider, direct, daemon int) {
	t.Helper()
	gotDirect, gotDaemon := provider.approvals()
	if gotDirect != direct || gotDaemon != daemon {
		t.Fatalf("approval writes direct=%d daemon=%d, want direct=%d daemon=%d", gotDirect, gotDaemon, direct, daemon)
	}
	t.Logf("approval writes direct=%d daemon=%d", gotDirect, gotDaemon)
}

func directReviewSteps(t *testing.T, r *directReviewProcessRig, wantAssignments, wantReceipts int) {
	t.Helper()
	st, err := store.Open(t.Context(), r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var assignments, receipts, attempts int
	err = st.Pool().QueryRow(t.Context(), `select
		(select count(*) from review_assignments where issue=$1 and repo=$2 and number=42 and head=$3),
		(select count(*) from submitted_reviews where issue=$1 and repo=$2 and number=42 and head=$3 and event='approve'
			and session=$4 and entry=1 and review_id=4201),
		(select count(*) from step_starts where issue=$1 and run='open' and role='reviewer' and generation=1
			and entry=1 and pr_repo=$2 and pr_number=42 and start_commit=$3)`,
		r.project+"-208", directReviewRepository, directReviewHead, directReviewSession).Scan(&assignments, &receipts, &attempts)
	if err != nil || assignments != wantAssignments || receipts != wantReceipts || attempts != 1 {
		t.Fatalf("retained assignments=%d receipts=%d original attempts=%d, want %d/%d/1: %v",
			assignments, receipts, attempts, wantAssignments, wantReceipts, err)
	}
}

func testInstalledDirectReview(t *testing.T, artifacts, scripts string, writer, restore directReviewBuild, client directReviewClient, trial string) {
	t.Helper()
	provider := &directReviewProvider{t: t, sharedActor: trial != "WrongReviewer" && trial != "IndependentReviewer" && !strings.HasPrefix(trial, "Control"),
		loseReply:       trial == "DroppedReply" || trial == "ControlDuplicate" || trial == "RollbackToLegacy",
		loseLegacyReply: trial == "UpgradeInterrupted"}
	r := newDirectReviewProcessRig(t, provider.answer)
	cli := writer.legion
	if writer.commit == directReviewLegacyCommit {
		cli = filepath.Join(artifacts, "candidate", "legion")
	}
	installDirectReviewCLI(t, r, cli)
	t.Logf("writer=%s@sha256:%s restore=%s@sha256:%s client=%s", writer.commit, writer.digest, restore.commit, restore.digest, client)
	stop := r.start(writer.legion)
	stop()
	seedDirectReview(t, r, writer.commit != directReviewLegacyCommit)
	stop = r.start(writer.legion)
	submit := func() (directReviewAnswer, int) {
		answer, status, contract := client.call(t, r, artifacts, scripts, "submit_review", "approve", directReviewBody)
		wantContract := "435"
		if client.version == "34.0.5" || client.version == "17.0.7" {
			wantContract = "426"
		}
		if contract != wantContract {
			t.Fatalf("published client sent contract %q, want %q: %+v", contract, wantContract, answer)
		}
		return answer, status
	}

	switch trial {
	case "ControlNew", "ControlDuplicate":
		wantDirect := 0
		if trial == "ControlDuplicate" {
			command := fmt.Sprintf("gh approve-direct %q %q %q %q %q %q", directReviewRepository, directReviewOriginalActor,
				directReviewRepositoryNode, directReviewPullNode, directReviewHead, directReviewBody)
			out, err := followDirectReview(t, r, command)
			if err == nil {
				t.Fatalf("direct control expected a lost approval reply: %s", out)
			}
			t.Logf("original reviewer's direct call lost its accepted reply: %s", out)
			wantDirect = 1
			requireApprovalWrites(t, provider, 1, 0)
			stop()
			stop = r.start(restore.legion)
		}
		answer, status := submit()
		requireDirectReviewReceipt(t, answer, status, int64(4201+wantDirect))
		requireApprovalWrites(t, provider, wantDirect, 1)
		t.Log("RED: a valid legacy request reached a daemon approval write")
		stop()
	case "UpgradeOpen":
		stop()
		stop = r.start(restore.legion)
		directReviewSteps(t, r, 1, 0)
		answer, status := submit()
		requireApprovalWrites(t, provider, 0, 0)
		if status != http.StatusConflict || !answer.Error || !strings.Contains(answer.Text, "REVIEW_APPROVAL_DIRECT_REQUIRED") ||
			strings.Contains(answer.Text, "gh approve-direct") {
			t.Fatalf("unproved legacy assignment received HTTP %d and %+v, want refusal with the assignment open and no command", status, answer)
		}
		directReviewSteps(t, r, 1, 0)
		stop()
	case "UpgradeInterrupted", "UpgradePosted":
		answer, status := submit()
		if trial == "UpgradePosted" {
			requireDirectReviewReceipt(t, answer, status, 4201)
		} else if status != http.StatusBadGateway || !answer.Error || !strings.Contains(answer.Text, "GITHUB_WRITE_FAILED") {
			t.Fatalf("legacy daemon that lost its accepted approval reply returned HTTP %d and %+v", status, answer)
		}
		requireApprovalWrites(t, provider, 0, 1)
		stop()
		stop = r.start(restore.legion)
		answer, status = submit()
		if trial == "UpgradePosted" {
			requireDirectReviewReceipt(t, answer, status, 4201)
		} else if status != http.StatusConflict || !answer.Error || !strings.Contains(answer.Text, "REVIEW_APPROVAL_UNCERTAIN") {
			t.Fatalf("unproved historical attempt returned HTTP %d and %+v, want REVIEW_APPROVAL_UNCERTAIN", status, answer)
		} else {
			directReviewSteps(t, r, 1, 0)
		}
		requireApprovalWrites(t, provider, 0, 1)
		stop()
		stop = r.start(restore.legion)
		replay, replayStatus := submit()
		if replayStatus != status || replay != answer {
			t.Fatalf("restart changed the original approval response from %d/%+v to %d/%+v", status, answer, replayStatus, replay)
		}
		requireApprovalWrites(t, provider, 0, 1)
		stop()
	default:
		if trial == "FreshAfterRestore" {
			stop()
			stop = r.start(restore.legion)
		}
		answer, status := submit()
		command := directReviewInstructions(t, answer, status)
		directReviewSteps(t, r, 1, 0)
		requireApprovalWrites(t, provider, 0, 0)
		if trial == "IdentityConflict" {
			provider.mu.Lock()
			provider.conflict = true
			provider.mu.Unlock()
		}
		out, err := followDirectReview(t, r, command)
		if wantError := trial == "IdentityConflict" || trial == "WrongReviewer" || provider.loseReply; (err != nil) != wantError {
			t.Fatalf("running the installed client's recovery command got err=%v, want error %t: %s", err, wantError, out)
		}
		t.Logf("original reviewer's recovery command returned %v: %s", err, out)
		if trial == "IdentityConflict" || trial == "WrongReviewer" {
			requireApprovalWrites(t, provider, 0, 0)
			provider.mu.Lock()
			reads, attempts := provider.targetReads, provider.directAttempts
			provider.mu.Unlock()
			if reads != 1 || attempts != 0 {
				t.Fatalf("identity conflict made %d target reads and %d direct mutation attempts, want 1 and 0", reads, attempts)
			}
			directReviewSteps(t, r, 1, 0)
			retry, retryStatus := submit()
			if retryStatus != http.StatusConflict || !retry.Error || !strings.Contains(retry.Text, "REVIEW_APPROVAL_UNCERTAIN") {
				t.Fatalf("conflicting approval authority returned HTTP %d and %+v, want REVIEW_APPROVAL_UNCERTAIN", retryStatus, retry)
			}
			stop()
			return
		}
		requireApprovalWrites(t, provider, 1, 0)
		if trial == "DroppedReply" || trial == "RollbackToLegacy" {
			stop()
			stop = r.start(restore.legion)
		}
		for range 2 {
			answer, status = submit()
			requireDirectReviewReceipt(t, answer, status, 4201)
		}
		requireApprovalWrites(t, provider, 1, 0)
		directReviewSteps(t, r, 0, 1)
		for i, event := range []string{"comment", "request_changes"} {
			answer, status, _ := client.call(t, r, artifacts, scripts, "submit_review", event, "Feedback after restoring the daemon: "+event)
			requireDirectReviewReceipt(t, answer, status, int64(4202+i))
		}
		provider.mu.Lock()
		feedback := append([]directReviewObserved{}, provider.state...)
		provider.mu.Unlock()
		if len(feedback) != 3 || feedback[1].Event != "COMMENT" || feedback[2].Event != "REQUEST_CHANGES" ||
			feedback[1].Head != directReviewHead || feedback[2].Head != directReviewHead {
			t.Fatalf("post-restore feedback did not post once each at the assigned commit: %+v", feedback)
		}
		requireApprovalWrites(t, provider, 1, 0)
		stop()
	}
}

func TestInstalledDirectReviewQualification(t *testing.T) {
	artifacts := os.Getenv("DIRECT_REVIEW_ARTIFACTS")
	if artifacts == "" {
		t.Skip("DIRECT_REVIEW_ARTIFACTS must name the local installation of the pinned daemon and npm builds")
	}
	scripts := os.Getenv("DIRECT_REVIEW_CLIENT_DRIVERS")
	if scripts == "" {
		scripts = filepath.Join(proofCheckoutRoot(t), "scripts", "e2e", "lib")
	}
	legacy := identifiedDirectReviewBuild(t, filepath.Join(artifacts, "legacy", "legion"), directReviewLegacyCommit)
	candidate := identifiedDirectReviewBuild(t, filepath.Join(artifacts, "candidate", "legion"), directReviewCandidateCommit)
	for _, client := range []directReviewClient{
		{"pi-legion", "34.0.5"}, {"pi-legion", "35.26.1"}, {"claude-envoy", "17.0.7"}, {"claude-envoy", "18.25.1"},
	} {
		t.Run(client.String(), func(t *testing.T) {
			for _, item := range []struct {
				trial          string
				writer, second directReviewBuild
			}{
				{"ControlNew", legacy, legacy},
				{"ControlDuplicate", legacy, legacy},
				{"UpgradeOpen", legacy, candidate},
				{"UpgradeInterrupted", legacy, candidate},
				{"UpgradePosted", legacy, candidate},
				{"IdentityConflict", candidate, candidate},
				{"WrongReviewer", candidate, candidate},
				{"IndependentReviewer", candidate, candidate},
				{"FreshAfterRestore", candidate, candidate},
				{"DroppedReply", candidate, candidate},
				{"RollbackToLegacy", candidate, legacy},
			} {
				t.Run(item.trial, func(t *testing.T) {
					testInstalledDirectReview(t, artifacts, scripts, item.writer, item.second, client, item.trial)
				})
			}
		})
		t.Run(client.String()+"-local-release-pair", func(t *testing.T) {
			for _, trial := range []string{"FreshAfterRestore", "DroppedReply"} {
				t.Run(trial, func(t *testing.T) {
					testInstalledDirectReview(t, artifacts, scripts, candidate, legacy, client, trial)
				})
			}
		})
		t.Run(client.String()+"-signed", func(t *testing.T) {
			for _, name := range []string{"FirstRelease", "Successor"} {
				t.Run(name, func(t *testing.T) {
					writer, restore := directReviewReleasePair(t, name)
					for _, trial := range []string{"FreshAfterRestore", "DroppedReply"} {
						t.Run(trial, func(t *testing.T) {
							testInstalledDirectReview(t, artifacts, scripts, writer, restore, client, trial)
						})
					}
				})
			}
		})
	}
}

type directReviewReleasedInput struct {
	Legion       string `json:"legion"`
	Commit       string `json:"commit"`
	DaemonDigest string `json:"legiondSha256"`
	CLIDigest    string `json:"legionSha256"`
}

func directReviewReleasePair(t *testing.T, name string) (directReviewBuild, directReviewBuild) {
	t.Helper()
	path := os.Getenv("DIRECT_REVIEW_RELEASE_BUILDS")
	if path == "" {
		t.Skip("requires the signature-verified compatible restore, first release, and successor installations and their pinned commits and digests")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var inputs struct {
		CompatibleRestore directReviewReleasedInput `json:"compatibleRestore"`
		First             directReviewReleasedInput `json:"firstRelease"`
		Successor         directReviewReleasedInput `json:"successor"`
	}
	if err := json.Unmarshal(body, &inputs); err != nil {
		t.Fatal(err)
	}
	if inputs.First.Commit == inputs.CompatibleRestore.Commit || inputs.First.Commit == inputs.Successor.Commit ||
		inputs.CompatibleRestore.Commit == inputs.Successor.Commit {
		t.Fatal("release pairing requires the restore, first release, and successor to be distinct")
	}
	writer, restore := inputs.First, inputs.CompatibleRestore
	if name == "Successor" {
		writer, restore = inputs.Successor, inputs.First
	}
	identify := func(input directReviewReleasedInput) directReviewBuild {
		t.Helper()
		b := identifiedDirectReviewBuild(t, input.Legion, input.Commit)
		if b.digest != input.DaemonDigest || b.cliDigest != input.CLIDigest {
			t.Fatalf("installed release %s has legion/legiond SHA-256 %s/%s, want %s/%s",
				b.commit, b.cliDigest, b.digest, input.CLIDigest, input.DaemonDigest)
		}
		return b
	}
	return identify(writer), identify(restore)
}
