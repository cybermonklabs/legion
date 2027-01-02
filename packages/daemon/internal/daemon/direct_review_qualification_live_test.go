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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	head, base          string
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
			"head": map[string]any{"sha": p.head, "repo": repo}, "base": map[string]any{"sha": p.base, "ref": "main", "repo": repo}})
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
		if err := json.NewDecoder(r.Body).Decode(&obs); err != nil || !app || obs.Head != p.head {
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
			if !direct || call.Variables["pull"] != directReviewPullNode || call.Variables["head"] != p.head ||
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
		writeJSON(map[string]any{"data": map[string]any{"viewer": viewer, "node": map[string]any{"id": node, "number": 42, "headRefOid": p.head, "state": "OPEN",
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

func (c directReviewClient) contract() string {
	if c.version == "34.0.5" || c.version == "17.0.7" {
		return "426"
	}
	return "435"
}

func (c directReviewClient) registrar(t *testing.T, artifacts string) directReviewBuild {
	t.Helper()
	commit := "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4"
	if c.contract() == "426" {
		commit = "16badd74a1f22d6facda35828f9317e8070bd417"
	}
	return identifiedDirectReviewBuild(t, filepath.Join(artifacts, "registrar-"+c.contract(), "legion"), commit)
}

type directReviewAnswer struct {
	Present bool   `json:"present"`
	Text    string `json:"text"`
	Error   bool   `json:"error"`
	receipt struct {
		ReviewID int64
		Head     string
	}
}

type installedReviewSession struct {
	dir, command, log, head string
	client                  directReviewClient
	mu                      sync.Mutex
	request                 int
	registers               int
	status                  int
	wire                    string
	receipt                 []byte
}

func (c directReviewClient) prepare(t *testing.T, r *directReviewProcessRig, artifacts, scripts string) *installedReviewSession {
	t.Helper()
	base, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", r.port))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.home, "reviewer")
	config := filepath.Join(dir, "claude")
	transcript := filepath.Join(config, "projects", "-fixture", directReviewSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	session := &installedReviewSession{dir: dir, log: filepath.Join(dir, "driver.log"), client: c, head: r.reviewHead}
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.ModifyResponse = func(resp *http.Response) error {
		session.mu.Lock()
		defer session.mu.Unlock()
		switch resp.Request.URL.Path {
		case "/legion/v1/claims/register":
			session.registers++
			t.Logf("installed client=%s registration HTTP=%d", c, resp.StatusCode)
		case "/legion/v1/grants":
			t.Logf("installed client=%s grant contract=%q HTTP=%d",
				c, resp.Request.Header.Get("Legion-Plugin-Contract"), resp.StatusCode)
		case "/legion/v1/reviews/submit", "/legion/v1/handoff/complete":
			session.status = resp.StatusCode
			session.wire = resp.Request.Header.Get("Legion-Plugin-Contract")
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}
			session.receipt = body
			resp.Body = io.NopCloser(bytes.NewReader(body))
		}
		return nil
	}
	driverDaemon := httptest.NewServer(proxy)
	t.Cleanup(driverDaemon.Close)
	issue := r.project + "-208"
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	owners := filepath.Join(dir, "owners")
	env := map[string]string{
		"PATH": dir + ":" + os.Getenv("PATH"), "HOME": dir, "LEGION_DAEMON_URL": driverDaemon.URL, "LEGION_PROJECT": strings.ToLower(r.project),
		"LEGION_TREE": issue, "LEGION_ISSUE": issue, "LEGION_ROLE": "reviewer", "LEGION_WORKSPACE": dir, "LEGION_STATE_DIR": r.stateDir,
		"ENVOY_URL": r.envoy, "ENVOY_NATS_URL": r.broker,
		"CLAUDE_CODE_SESSION_ID": directReviewSession, "CLAUDE_CONFIG_DIR": config, "CLAUDE_PLUGIN_DATA": filepath.Join(dir, "plugin-data"),
		"DIRECT_REVIEW_PI_SESSION_ID": directReviewSession, "DIRECT_REVIEW_PI_SESSION_FILE": transcript,
		"DIRECT_REVIEW_CONTROL_DIR": dir, "CLAUDE_PROJECT_DIR": dir, "DISPATCH_STATE_DIR": filepath.Join(dir, "dispatch"),
		"LEGION_GH_PATH": gh, "GH_CONFIG_DIR": ghconfig.Dir(owners, "acme"), "LEGION_GH_OWNERS_DIR": owners,
		"HTTPS_PROXY": r.proxy, "SSL_CERT_FILE": r.ca,
	}
	environment, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	environmentFile := filepath.Join(dir, "environment.json")
	if err := os.WriteFile(environmentFile, environment, 0600); err != nil {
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
	bundle := "legion.js"
	if c.family == "claude-envoy" {
		bundle = "envoy-channel.js"
	}
	pins := map[string]string{
		"pi-legion-34.0.5":     "a3cf02c81af38c4e4ae63ef2578219851828c36cc7752a49248b84867cfd10de",
		"pi-legion-35.26.1":    "ab714eb5f5be5f3c5344140457f02002bed40f6af7a72bbc05400549ec8cf7b1",
		"claude-envoy-17.0.7":  "4ce5eca18be62a407f89a9f63c0f6979ed176fa5b3237197c3e2febb75b01a0e",
		"claude-envoy-18.25.1": "4f4c346ac46a4356a5091f17c3f5c8190e67f4a25b9339612de2746828b39947",
	}
	source, err := os.ReadFile(filepath.Join(pkg, "dist", bundle))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(source))
	if digest != pins[c.String()] {
		t.Fatalf("published client %s bundle SHA-256 %s, want %s", c, digest, pins[c.String()])
	}
	t.Logf("installed client artifact=%s bundle=%s sha256=%s", c, bundle, digest)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	session.command = strings.Join([]string{shellprefix.Literal(bun), shellprefix.Literal(filepath.Join(scripts, entry)),
		shellprefix.Literal(pkg), shellprefix.Literal(environmentFile), "--serve", "2>>" + shellprefix.Literal(session.log)}, " ")
	r.reviewer = session
	return session
}

func (s *installedReviewSession) call(t *testing.T, path string, args map[string]any) (directReviewAnswer, int, string) {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.status, s.wire, s.receipt = 0, "", nil
	s.request++
	at := s.request
	s.mu.Unlock()
	request := filepath.Join(s.dir, fmt.Sprintf("request-%d.json", at))
	if err := os.WriteFile(request+".tmp", encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(request+".tmp", request); err != nil {
		t.Fatal(err)
	}
	var output []byte
	if !testwait.Holds(45*time.Second, 50*time.Millisecond, func() bool {
		if reason, err := os.ReadFile(filepath.Join(s.dir, "driver-error")); err == nil {
			t.Fatalf("installed %s driver: %s", s.client, reason)
		}
		output, err = os.ReadFile(filepath.Join(s.dir, fmt.Sprintf("answer-%d.json", at)))
		return err == nil
	}) {
		log, _ := os.ReadFile(s.log)
		t.Fatalf("installed %s did not answer %s: %v\n%s", s.client, path, err, log)
	}
	var answer directReviewAnswer
	if err := json.Unmarshal(output, &answer); err != nil {
		t.Fatalf("decode %s output %q: %v", s.client, output, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if path == "submit_review" && s.status == http.StatusOK {
		if err := json.Unmarshal(s.receipt, &answer.receipt); err != nil {
			t.Fatalf("read review receipt from %s: %v", s.client, err)
		}
	}
	if s.registers != 1 {
		t.Fatalf("installed %s registered %d times, want one registration before replacement", s.client, s.registers)
	}
	t.Logf("installed client=%s op=%s contract=%q HTTP=%d tool error=%t text=%q", s.client, path, s.wire, s.status, answer.Error, answer.Text)
	return answer, s.status, s.wire
}

func (s *installedReviewSession) submit(t *testing.T, event, body string) (directReviewAnswer, int, string) {
	t.Helper()
	return s.call(t, "submit_review", map[string]any{"op": "submit_review", "event": event, "body": body, "head": s.head,
		"pull_request": map[string]any{"repo": directReviewRepository, "number": 42}})
}

func seedDirectReviewLaunch(t *testing.T, r *directReviewProcessRig) {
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
	branch := claim.IssueBranch(issue)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,repo,github_repo,default_branch,title,phase,status,dispatch_status,rank,last_dispatch_seq,generation,tree_generation)
		values ($1,$1,$2,$3,$3,'main','Direct approval fixture','reviewing','in_progress','in_progress','a',0,1,1)`, issue, r.project, directReviewRepository); err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(ctx, st.Pool(), "queue the original review under its installed registrar", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project,tree,epoch,authority) values ($1,$2,1,'workflow')`, project, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into slots (issue,index,admitted_at) values ($1,1,now())`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
			values ($1,1,0,'default','','',now())`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue,generation,task,plan_version,block_text,steps_by_default,state,running_kind,position,branch)
			values ($1,1,'default',0,'The project''s default steps.',true,'running','step',4,$2)`, issue, branch); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue,generation,task,position,role,type,agent_key,agent) values
			($1,1,'default',1,'planner','planning','','planner'),
			($1,1,'default',2,'implementer','implementation','','implementer'),
			($1,1,'default',3,'tester','testing','','tester'),
			($1,1,'default',4,'reviewer','review','','reviewer'),
			($1,1,'default',5,'acceptance','review','owner','')`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into plan_branches (issue,generation,branch,one_task)
			values ($1,1,$2,true)`, issue, branch); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pull_requests (issue,repo,number,branch,base,head_sha,head_updated_at,
			failing,check_runs,generation,snapshot,state,fix_attempts,blocked_attempts,head_counted)
			values ($1,$2,42,$3,'main',$4,now(),'[]','[]',1,'','open',0,0,'')`, issue, directReviewRepository, branch, r.reviewHead); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,place,starts,claim,started_at,run,entry,entry_task,branch,role,pr_repo,pr_number,start_commit)
			values ($1,1,'default','step',4,1,$2,now(),'open',1,$3,$4,'reviewer',$5,42,$6)`,
			issue, reviewer, directReviewBody, branch, directReviewRepository, r.reviewHead); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(issue, record.SuperviseRequest{
			Op: "start", Tree: issue, Role: claim.RoleReviewer, Claim: reviewer, Task: directReviewBody,
			PlanTask: "default", Generation: 1, Phase: "reviewing", Entry: 1,
		}, time.Now().UTC())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	logDirectReviewStartInputs(t, st, issue, "seed committed")
}

func logDirectReviewStartInputs(t *testing.T, st *store.Store, issue, when string) {
	t.Helper()
	var snapshot string
	err := st.Pool().QueryRow(t.Context(), `select jsonb_build_object(
		'issue', (select jsonb_build_object('generation', generation, 'treeGeneration', tree_generation,
			'phase', phase, 'status', status, 'dispatchStatus', dispatch_status, 'lastDispatchSeq', last_dispatch_seq)
			from issues where key=$1),
		'runs', (select coalesce(jsonb_agg(jsonb_build_object('claim', claim, 'generation', generation,
			'task', task, 'kind', kind, 'place', to_jsonb(s)->'place', 'attempt', to_jsonb(s)->'attempt',
			'starts', to_jsonb(s)->'starts', 'role', role, 'run', run, 'entry', entry)), '[]')
			from step_starts s where issue=$1),
		'planTasks', (select coalesce(jsonb_agg(jsonb_build_object('generation', generation, 'task', task,
			'state', state, 'kind', running_kind, 'position', position, 'joinReported', join_reported)), '[]')
			from plan_tasks where issue=$1),
		'planSteps', (select coalesce(jsonb_agg(jsonb_build_object('generation', generation, 'task', task,
			'position', position, 'role', role, 'together', together)), '[]') from plan_steps where issue=$1),
		'planVersions', (select coalesce(jsonb_agg(jsonb_build_object('generation', generation, 'version', version)), '[]')
			from issue_plans where issue=$1),
		'claims', (select coalesce(jsonb_agg(jsonb_build_object('claim', token, 'generation', generation,
			'issue', issue, 'role', role, 'state', state, 'lastStartRow', last_start_row)), '[]') from claims where issue=$1),
		'starts', (select coalesce(jsonb_agg(jsonb_build_object('row', id, 'claim', payload->>'claim',
			'generation', payload->>'generation', 'phase', payload->>'phase', 'task', payload->>'planTask',
			'entry', payload->>'entry', 'lastError', last_error)), '[]') from outbox
			where issue=$1 and kind='supervise' and payload->>'op'='start'))::text`, issue).Scan(&snapshot)
	if err != nil {
		t.Logf("registrar start inputs (%s): %v", when, err)
		return
	}
	t.Logf("registrar start inputs (%s): %s", when, snapshot)
}

func (s *installedReviewSession) failIfStartRefused(t *testing.T, r *directReviewProcessRig, st *store.Store) {
	t.Helper()
	if !strings.Contains(r.launchLog.String(), "this start's step no longer stands") {
		return
	}
	logDirectReviewStartInputs(t, st, r.project+"-208", "supervisor refused the start")
	t.Fatalf("installed %s reviewer was refused before launch: the registrar's start step no longer stands", s.client)
}

type installedReviewTurn struct {
	token, transcript, locator, processStart, turnStart string
	pid                                                 int
	generation                                          int64
}

func (s *installedReviewSession) readTurn(t *testing.T, r *directReviewProcessRig) installedReviewTurn {
	t.Helper()
	st, err := store.Open(t.Context(), r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var turn installedReviewTurn
	if !testwait.Holds(55*time.Second, 75*time.Millisecond, func() bool {
		s.failIfStartRefused(t, r, st)
		err = st.Pool().QueryRow(t.Context(), `select c.token,c.session_file,c.locator::text,c.generation,c.last_turn_start::text
			from claims c join claim_launches l on l.claim=c.token and l.generation=c.generation
			where c.issue=$1 and c.role='reviewer' and c.session=$2 and c.state='working'
			and c.plugin_contract::text=$3 and c.capability_hash is not null and c.last_turn_start is not null`,
			r.project+"-208", directReviewSession, s.client.contract()).Scan(&turn.token, &turn.transcript, &turn.locator, &turn.generation, &turn.turnStart)
		if err != nil {
			return false
		}
		pidFile, readErr := os.ReadFile(filepath.Join(s.dir, "turn-started"))
		if readErr != nil {
			err = readErr
			return false
		}
		turn.pid, err = strconv.Atoi(string(pidFile))
		if err != nil {
			t.Fatalf("read installed %s client PID: %v", s.client, err)
		}
		turn.processStart, err = registry.ProcessStart(turn.pid)
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.registers == 1 && err == nil
	}) {
		log, _ := os.ReadFile(s.log)
		t.Fatalf("installed %s did not retain a registered working reviewer: %v\n%s", s.client, err, log)
	}
	t.Logf("installed client=%s contract=%s registered working claim=%s session=%s generation=%d pid=%d processStart=%s turnStart=%s launchRecord=true",
		s.client, s.client.contract(), turn.token, directReviewSession, turn.generation, turn.pid, turn.processStart, turn.turnStart)
	return turn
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
	architect, err := claim.NewToken(strings.ToLower(r.project), issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(ctx, st.Pool(), "seed the reviewed pull's assignment", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		if immutable {
			return record.NewStore().PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1,
				OwnPullRequest: 42, Repo: directReviewRepository, Number: 42, Head: r.reviewHead, AssignedBy: string(architect), AssignedAt: time.Now().UTC(),
				RepositoryNode: directReviewRepositoryNode, PullRequestNode: directReviewPullNode})
		}
		_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
			values ($1,1,1,42,$2,42,$3,$4,now())`, issue, directReviewRepository, r.reviewHead, architect)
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

func (s *installedReviewSession) follow(t *testing.T, command string) (string, error) {
	t.Helper()
	answer, _, _ := s.call(t, "approve-direct", map[string]any{"shell": command})
	if !answer.Present || answer.Error {
		return answer.Text, fmt.Errorf("the reviewer command failed: %s", answer.Text)
	}
	return answer.Text, nil
}

func (s *installedReviewSession) instructions(t *testing.T, answer directReviewAnswer, status int) string {
	t.Helper()
	if !answer.Present || !answer.Error || status != http.StatusConflict {
		t.Fatalf("valid installed legacy tool got HTTP %d and %+v, want a refusal with recovery instructions", status, answer)
	}
	_, command, ok := strings.Cut(answer.Text, "gh approve-direct ")
	if !ok || !strings.Contains(command, directReviewRepositoryNode) || !strings.Contains(command, directReviewPullNode) || !strings.Contains(command, s.head) {
		t.Fatalf("installed legacy client did not show a command for the original pull and commit: %q", answer.Text)
	}
	return "gh approve-direct " + command
}

func (s *installedReviewSession) requireReceipt(t *testing.T, answer directReviewAnswer, status int, review int64) {
	t.Helper()
	if !answer.Present || answer.Error || status != http.StatusOK || answer.receipt.ReviewID != review || answer.receipt.Head != s.head {
		t.Fatalf("installed client received HTTP %d and %+v, want review %d at %s", status, answer, review, s.head)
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
		r.project+"-208", directReviewRepository, r.reviewHead, directReviewSession).Scan(&assignments, &receipts, &attempts)
	if err != nil || assignments != wantAssignments || receipts != wantReceipts || attempts != 1 {
		t.Fatalf("retained assignments=%d receipts=%d original attempts=%d, want %d/%d/1: %v",
			assignments, receipts, attempts, wantAssignments, wantReceipts, err)
	}
}

func reportRestoredReview(t *testing.T, r *directReviewProcessRig, session *installedReviewSession, turn installedReviewTurn) {
	t.Helper()
	const note = "Reviewed the assigned commit after restoring the daemon."
	report, err := json.Marshal(map[string]string{"head": r.reviewHead, "note": note})
	if err != nil {
		t.Fatal(err)
	}
	answer, status, contract := session.call(t, "handoff_complete", map[string]any{
		"op": "handoff_complete", "summary": note, "verdict": "pass", "report": string(report),
	})
	if status/100 != 2 || contract != session.client.contract() || !answer.Present || answer.Error {
		t.Fatalf("installed legacy report returned HTTP %d, contract %q, answer %+v", status, contract, answer)
	}
	st, err := store.Open(t.Context(), r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var ended int
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		err = st.Pool().QueryRow(t.Context(), `select count(*) from step_starts
			where issue=$1 and claim=$2 and role='reviewer' and entry=1 and run='ended' and end_commit=$3`,
			r.project+"-208", turn.token, r.reviewHead).Scan(&ended)
		return err == nil && ended == 1
	}) {
		t.Fatalf("read the original review's durable completion after restore: %d receipts, %v", ended, err)
	}
	t.Logf("legacy report completed original claim=%s head=%s", turn.token, r.reviewHead)
}

func testInstalledDirectReview(t *testing.T, artifacts, scripts string, writer, restore directReviewBuild, client directReviewClient, trial string) {
	t.Helper()
	provider := &directReviewProvider{t: t, sharedActor: trial != "WrongReviewer" && trial != "IndependentReviewer" && !strings.HasPrefix(trial, "Control"),
		loseReply:       trial == "DroppedReply" || trial == "ControlDuplicate" || trial == "RollbackToLegacy",
		loseLegacyReply: trial == "UpgradeInterrupted"}
	r := newDirectReviewProcessRig(t, provider)
	cli := writer.legion
	if writer.commit == directReviewLegacyCommit {
		cli = filepath.Join(artifacts, "candidate", "legion")
	}
	installDirectReviewCLI(t, r, cli)
	t.Logf("writer=%s@sha256:%s restore=%s@sha256:%s client=%s", writer.commit, writer.digest, restore.commit, restore.digest, client)
	registrar := client.registrar(t, artifacts)
	t.Logf("registrar=legion-v%s commit=%s cli_sha256=%s daemon_sha256=%s contract=%s",
		map[string]string{"426": "36.0.4", "435": "40.10.15"}[client.contract()], registrar.commit, registrar.cliDigest, registrar.digest, client.contract())
	session := client.prepare(t, r, artifacts, scripts)
	stop := r.start(registrar.legion)
	stop()
	seedDirectReviewLaunch(t, r)
	stop = r.start(registrar.legion)
	turn := session.readTurn(t, r)
	stop()
	start := func(build directReviewBuild) func() {
		stop := r.start(build.legion)
		if got := session.readTurn(t, r); got != turn {
			t.Fatalf("daemon replacement changed the original review turn from %+v to %+v", turn, got)
		}
		return stop
	}
	stop = start(writer)
	seedDirectReview(t, r, writer.commit != directReviewLegacyCommit)
	t.Log("writer-schema fixture input: review assignment for the pull bound to the original step")
	submit := func() (directReviewAnswer, int) {
		if got := session.readTurn(t, r); got != turn {
			t.Fatalf("review submission did not use the same original turn: %+v", got)
		}
		answer, status, contract := session.submit(t, "approve", directReviewBody)
		if contract != client.contract() {
			t.Fatalf("published client sent contract %q, want %q: %+v", contract, client.contract(), answer)
		}
		return answer, status
	}
	localControl := writer.commit != directReviewLegacyCommit && restore.commit == directReviewLegacyCommit && trial != "RollbackToLegacy"

	switch trial {
	case "ControlNew", "ControlDuplicate":
		wantDirect := 0
		if trial == "ControlDuplicate" {
			command := fmt.Sprintf("gh approve-direct %q %q %q %q %q %q", directReviewRepository, directReviewOriginalActor,
				directReviewRepositoryNode, directReviewPullNode, r.reviewHead, directReviewBody)
			out, err := session.follow(t, command)
			if err == nil {
				t.Fatalf("direct control expected a lost approval reply: %s", out)
			}
			t.Logf("original reviewer's direct call lost its accepted reply: %s", out)
			wantDirect = 1
			requireApprovalWrites(t, provider, 1, 0)
			stop()
			stop = start(restore)
		}
		answer, status := submit()
		session.requireReceipt(t, answer, status, int64(4201+wantDirect))
		requireApprovalWrites(t, provider, wantDirect, 1)
		if got := session.readTurn(t, r); got != turn {
			t.Fatalf("legacy approval finished in another reviewer turn: %+v", got)
		}
		t.Log("RED: a valid legacy request reached a daemon approval write")
		stop()
	case "UpgradeOpen":
		stop()
		stop = start(restore)
		directReviewSteps(t, r, 1, 0)
		answer, status := submit()
		requireApprovalWrites(t, provider, 0, 0)
		if status != http.StatusConflict || !answer.Error || !strings.Contains(answer.Text, "REVIEW_APPROVAL_DIRECT_REQUIRED") ||
			strings.Contains(answer.Text, "gh approve-direct") {
			t.Fatalf("unproved legacy assignment received HTTP %d and %+v, want refusal with the assignment open and no command", status, answer)
		}
		directReviewSteps(t, r, 1, 0)
		reportRestoredReview(t, r, session, turn)
		stop()
	case "UpgradeInterrupted", "UpgradePosted":
		answer, status := submit()
		if trial == "UpgradePosted" {
			session.requireReceipt(t, answer, status, 4201)
		} else if status != http.StatusBadGateway || !answer.Error || !strings.Contains(answer.Text, "GITHUB_WRITE_FAILED") {
			t.Fatalf("legacy daemon that lost its accepted approval reply returned HTTP %d and %+v", status, answer)
		}
		requireApprovalWrites(t, provider, 0, 1)
		stop()
		stop = start(restore)
		answer, status = submit()
		if trial == "UpgradePosted" {
			session.requireReceipt(t, answer, status, 4201)
		} else if status != http.StatusConflict || !answer.Error || !strings.Contains(answer.Text, "REVIEW_APPROVAL_UNCERTAIN") {
			t.Fatalf("unproved historical attempt returned HTTP %d and %+v, want REVIEW_APPROVAL_UNCERTAIN", status, answer)
		} else {
			directReviewSteps(t, r, 1, 0)
		}
		requireApprovalWrites(t, provider, 0, 1)
		stop()
		stop = start(restore)
		replay, replayStatus := submit()
		if replayStatus != status || replay != answer {
			t.Fatalf("restart changed the original approval response from %d/%+v to %d/%+v", status, answer, replayStatus, replay)
		}
		requireApprovalWrites(t, provider, 0, 1)
		reportRestoredReview(t, r, session, turn)
		stop()
	default:
		if trial == "FreshAfterRestore" {
			stop()
			stop = start(restore)
		}
		answer, status := submit()
		if localControl && trial == "FreshAfterRestore" {
			session.requireReceipt(t, answer, status, 4201)
			requireApprovalWrites(t, provider, 0, 1)
			t.Log("RED: a fresh approval after restoring the incompatible legacy daemon caused a daemon approval write")
			stop()
			return
		}
		command := session.instructions(t, answer, status)
		directReviewSteps(t, r, 1, 0)
		requireApprovalWrites(t, provider, 0, 0)
		if trial == "IdentityConflict" {
			provider.mu.Lock()
			provider.conflict = true
			provider.mu.Unlock()
		}
		out, err := session.follow(t, command)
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
			stop = start(restore)
			if localControl || trial == "RollbackToLegacy" {
				answer, status = submit()
				direct, daemon := provider.approvals()
				if direct == 1 && (daemon != 0 || status == http.StatusConflict && strings.Contains(answer.Text, "REVIEW_SUBMISSION_AMBIGUOUS")) {
					t.Logf("RED: legacy restore did not recover the original direct approval: HTTP=%d direct=%d daemon=%d answer=%+v", status, direct, daemon, answer)
					stop()
					return
				}
				session.requireReceipt(t, answer, status, 4201)
				requireApprovalWrites(t, provider, 1, 0)
				directReviewSteps(t, r, 0, 1)
				if localControl {
					t.Fatal("expected RED after local restore, but the legacy daemon recovered review 4201 without another write")
				}
				t.Log("rollback recovered review 4201 without another provider approval")
				stop()
				return
			}
		}
		for range 2 {
			answer, status = submit()
			session.requireReceipt(t, answer, status, 4201)
		}
		requireApprovalWrites(t, provider, 1, 0)
		directReviewSteps(t, r, 0, 1)
		for i, event := range []string{"comment", "request_changes"} {
			answer, status, _ := session.submit(t, event, "Feedback after restoring the daemon: "+event)
			session.requireReceipt(t, answer, status, int64(4202+i))
		}
		provider.mu.Lock()
		feedback := append([]directReviewObserved{}, provider.state...)
		provider.mu.Unlock()
		if len(feedback) != 3 || feedback[1].Event != "COMMENT" || feedback[2].Event != "REQUEST_CHANGES" ||
			feedback[1].Head != r.reviewHead || feedback[2].Head != r.reviewHead {
			t.Fatalf("post-restore feedback did not post once each at the assigned commit: %+v", feedback)
		}
		requireApprovalWrites(t, provider, 1, 0)
		reportRestoredReview(t, r, session, turn)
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
