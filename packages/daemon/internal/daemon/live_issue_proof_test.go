//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type liveIssueProof struct {
	liveProof
	rt          *fake.Runtime
	built       *built
	key         string
	number      int
	base, title string
	github      *liveGitHub
	seq         int64
}

func newLiveIssueProof(t *testing.T, script, base, title string) liveIssueProof {
	t.Helper()
	proof := newLiveProof(t, script)
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return liveIssueProof{
		liveProof: proof, rt: fake.NewRuntime(), built: &built{},
		key: proof.cfg.Project + "-1", number: int(number) + 1, base: base, title: title,
	}
}

func (p *liveIssueProof) seedImplementing(head string, entry int64) {
	t := p.t
	t.Helper()
	ctx := context.Background()
	p.board.show(p.key, "in_progress")
	p.write("the issue, its pull request and its slot", func(tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, p.records, record.Issue{
			Key: p.key, Repo: liveRepo, DefaultBranch: p.base, GitHubRepo: liveRepo, Tree: p.key, Project: p.cfg.Project,
			Title: p.title, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Implementing); err != nil {
			return err
		}
		if err := p.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: p.key, Repo: liveRepo, Number: p.number, Branch: "legion/" + p.key,
			HeadSHA: head, Base: p.base, Failing: []string{},
		}); err != nil {
			return err
		}
		if err := p.admit(ctx, tx, p.key); err != nil {
			return err
		}
		if entry == 0 {
			return nil
		}
		_, err := recordtest.SeedEntry(ctx, tx, p.records, p.key, claim.RoleImplementer,
			record.RunEntry{Entry: entry, Task: "Implement " + p.title + "."}, time.Time{})
		return err
	})
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", p.key, err)
	}
	implementer := p.token(claim.RoleImplementer)
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{
		Token: implementer, Project: p.project, Tree: p.key, Issue: p.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1, GivenEntry: entry, ServedEntry: entry,
	}); err != nil {
		t.Fatalf("record the implementer's unfinished launch: %v", err)
	}
	p.keepLaunch(implementer, 1)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		writePrompt(t, p.cfg, p.token(role))
	}
}

func (p *liveIssueProof) keepLaunch(token claim.Token, generation uint64) {
	p.t.Helper()
	p.write("the launch of "+string(token)+" the previous daemon recorded", func(tx pgx.Tx) error {
		return p.records.KeepLaunch(context.Background(), tx, record.LaunchKey{Claim: token, Generation: generation},
			runtime.RebuiltRoleProfile)
	})
}

func (p *liveIssueProof) seedGatedRoot(head string, entry int64) {
	t := p.t
	t.Helper()
	ctx := context.Background()
	p.seedImplementing(head, entry)
	approved := 1
	p.write("the root's approved design gate", func(tx pgx.Tx) error {
		return p.records.PutGate(ctx, tx, record.DesignGate{
			Issue: p.key, ArtifactID: "spec-" + p.key, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		})
	})
	p.board.approve("spec-"+p.key, approved, 1)
	architect := p.token(claim.RoleArchitect)
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: p.project, Tree: p.key, Issue: p.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	p.keepLaunch(architect, 1)
	writePrompt(t, p.cfg, architect)
}

func (p *liveIssueProof) write(what string, body func(tx pgx.Tx) error) {
	p.t.Helper()
	if err := store.Transact(context.Background(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		p.t.Fatalf("seed %s: %v", what, err)
	}
}

func (p *liveIssueProof) boot(tune func(*overrides)) {
	p.t.Helper()
	p.rt.InPod = true
	o := fakeRuntime(p.rt, p.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = p.github.url
	if tune != nil {
		tune(&o)
	}
	p.d = startDaemonLogging(p.t, p.cfg, o, p.log())
}

func (p *liveIssueProof) token(role claim.Role) claim.Token {
	p.t.Helper()
	token, err := claim.NewToken(p.project, p.key, role)
	if err != nil {
		p.t.Fatal(err)
	}
	return token
}

func (p *liveIssueProof) awaitLaunch(token claim.Token) runtime.SpawnSpec {
	p.t.Helper()
	testwait.Eventually(p.t, "the launch of "+string(token), func() bool { return p.launched(token) })
	return lastLaunch(p.t, p.rt, token)
}

func (p *liveIssueProof) launched(token claim.Token) bool {
	for _, call := range p.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			return true
		}
	}
	return false
}

func (p *liveIssueProof) waitFor(what string, want func(api.Issue) bool) api.Issue {
	p.t.Helper()
	var last api.Issue
	testwait.Eventually(p.t, what, func() bool {
		last = p.issue(p.key)
		return want(last)
	})
	return last
}

type liveSession struct {
	p          *liveIssueProof
	token      claim.Token
	role       claim.Role
	session    string
	generation uint64
}

// register waits for the launch of a role's claim, whose agent opens session.
func (p *liveIssueProof) register(role claim.Role, session string) *liveSession {
	p.t.Helper()
	token := p.token(role)
	launch := p.awaitLaunch(token)
	p.notices.holds(string(token), session)
	p.d.registers(token, launch.Generation, session)
	return &liveSession{p: p, token: token, role: role, session: session, generation: launch.Generation}
}

func (c *liveSession) ready() {
	c.p.t.Helper()
	c.p.d.tells(c.token, supervise.RequestReady{Claim: c.token, Generation: c.generation, Session: c.session, Launcher: true})
}

type liveClaimant struct{ *liveSession }

func (p *liveIssueProof) claimant(role claim.Role, session string) *liveClaimant {
	p.t.Helper()
	c := &liveClaimant{liveSession: p.register(role, session)}
	c.ready()
	return c
}

func (c *liveClaimant) startTurn() {
	t := c.p.t
	t.Helper()
	c.p.d.tells(c.token, supervise.StreamTurnStart{Claim: c.token, Generation: c.generation})
	testwait.Eventually(t, fmt.Sprintf("the %s's turn running", c.role), func() bool {
		return claimHeldIn(c.p.d.claim(c.token), supervise.StateWorking, nil)
	})
}

func (c *liveClaimant) endTurn() {
	t := c.p.t
	t.Helper()
	c.p.d.tells(c.token, supervise.StreamTurnEnd{Claim: c.token})
	testwait.Eventually(t, fmt.Sprintf("the %s out of its turn", c.role), func() bool {
		return claimHeldIn(c.p.d.claim(c.token), supervise.StateIdle, func() supervise.ClaimState {
			return storedClaimState(t, c.p.st.Pool(), c.token)
		})
	})
}

type liveGitHub struct {
	t                 *testing.T
	url               string
	key               string
	number            int
	base              string
	mergeState        string
	reportEmptyChecks bool
	also              map[string]any
	reviews           githubReviews
	mu                sync.Mutex
	sha               string
}

func (p *liveIssueProof) serveGitHub(g *liveGitHub) {
	p.t.Helper()
	g.t, g.key, g.number, g.base = p.t, p.key, p.number, p.base
	g.url = githubtest.Server(p.t, githubtest.Spec{Handle: g.ServeHTTP})
	p.github = g
}

func (g *liveGitHub) head(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sha = sha
}

func (g *liveGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		return
	}
	if req.Method == http.MethodPost && req.URL.Path == "/repos/"+liveRepo+"/git/refs" {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
		return
	}
	if req.Method == http.MethodGet && g.answer(w, req.URL.Path) {
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

func (g *liveGitHub) answer(w http.ResponseWriter, path string) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo)
	if !ours {
		other, isRepository := strings.CutPrefix(path, "/repos/")
		if parts := strings.Split(other, "/"); isRepository && len(parts) == 2 {
			g.write(w, map[string]any{"full_name": other, "default_branch": g.base})
			return true
		}
		return false
	}
	switch {
	case rest == "":
		g.write(w, map[string]any{"full_name": liveRepo, "default_branch": g.base})
	case rest == fmt.Sprintf("/pulls/%d", g.number):
		pull := map[string]any{
			"number": g.number, "state": "open", "mergeable": true,
			"base": map[string]string{"ref": g.base, "sha": liveBaseSHA},
			"head": map[string]string{"ref": "legion/" + g.key, "sha": g.sha},
		}
		if g.mergeState != "" {
			pull["mergeable_state"] = g.mergeState
		}
		g.write(w, pull)
	default:
		if answer, answered := g.also[rest]; answered {
			g.write(w, answer)
			return true
		}
		branch, isBranch := strings.CutPrefix(rest, "/git/ref/heads/")
		if !isBranch {
			return false
		}
		sha := liveBaseSHA
		if branch == "legion/"+g.key {
			sha = g.sha
		}
		g.write(w, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": sha}})
	}
	return true
}

const liveBaseSHA = "123456789abcdef0123456789abcdef012345678"

func (g *liveGitHub) write(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		g.t.Errorf("write the GitHub stand-in's answer: %v", err)
	}
}
