//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	taskNewsTree        = "task-bound"
	taskNewsDesignThird = "The reader takes three pages at a time, and keeps the third for the next read."
	// The line settleNews logs on commit for a worker its seam (QueueTaskClaimApprovalNews) takes, written out here
	// and not read from the constant, so the proof builds on a tree without the seam (the control on main).
	taskNewsSeamLine = "outbox design_changes queued no news-only start of a worker whose claim holds an active task binding; the told row stays owed"
	// The line settleNews logs on commit for each legacy news-only start it queued.
	taskNewsLegacyLine = "outbox design_changes queued a news-only start"
)

const (
	taskNewsStepOne   = "i-the-implementers-claim-holds-an-active-task-launch"
	taskNewsStepTwo   = "ii-the-workers-news-goes-only-through-the-task-path"
	taskNewsStepThree = "iii-the-architect-gets-its-news-start-and-begins-no-turn"
	taskNewsStepFour  = "iv-another-version-then-a-restart-on-the-same-store"
	taskNewsStepFive  = "v-the-confirmed-resend-credits-no-old-news"
)

// How a connection of the proof answers a prompt: as the harness's claimants do (the agent takes it and ends its
// turn), by acknowledging it with no turn (hold), or by acknowledging it and beginning its turn, which the proof ends
// once it has read the confirmation (read). In hold and read the connection first reads the claim's stored pending.
type taskNewsMode int

const (
	taskNewsAuto taskNewsMode = iota
	taskNewsHold
	taskNewsRead
)

type taskNewsLive struct {
	*versionNewsLive
	mu    sync.Mutex
	modes map[claim.Token]taskNewsMode
	seen  map[claim.Token][]taskNewsSend
}

// taskNewsSend is a prompt a hold or read connection was sent, with the claim's stored pending as the store held it
// when the prompt arrived, before the connection answered it.
type taskNewsSend struct {
	at       time.Time
	prompt   string
	delivery string
	pending  *supervise.Delivery
	err      error
	// told is the architect told rows of the claim's issue at the send, read for an architect's claim alone.
	told []taskNewsTold
}

type taskNewsTold struct {
	Versions    map[string]int `json:"versions"`
	OpeningOwed bool           `json:"opening_owed"`
}

// A worker whose claim holds an active task binding hears an approved design's news only through the task path
// (INFRA-10393): the daemon queues it no legacy news-only start, its told row stays owed, and the daemon logs the seam's
// line naming its claim; the root's architect still gets its news start. After a second approved version and a daemon
// restart on the same store, the architect's held start is sent again; once a turn confirms it, the claim store's copy
// of what it carried (supervise.Delivery.Carried) is never the news of the prompt the agent acked before the restart,
// and the architect's told row marks the newer version told only through a confirmed prompt that carried it.
//
// The implementer's active task binding is a task_agent_launches row the proof inserts, as newsReconcileRig.launch
// does (design_news_task_owned_test.go): this harness starts its workers through the daemon's legacy supervise start
// path, and the daemon's own task path binds a launch only for a task attempt of a native plan that Dispatch's task
// workflow reports (store.ReserveTaskLaunch), which the harness's scratch Dispatch does not hold for this tree.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, as TestAnApprovedVersionReachesItsHolderLive is.
func TestATaskBoundWorkersNewsGoesOnlyThroughTheTaskPathLive(t *testing.T) {
	r := &taskNewsLive{versionNewsLive: newVersionNewsLive(t), modes: map[claim.Token]taskNewsMode{}, seen: map[claim.Token][]taskNewsSend{}}
	r.boot()
	tree := r.trees[taskNewsTree]
	root := tree.root()
	architect, implementer := r.claimant(root, claim.RoleArchitect), r.claimant(root, claim.RoleImplementer)
	recordOutboxWrites(t, r.st.Pool())
	r.openTree(tree)
	r.settle(architect, implementer)
	started := r.outboxMark()

	r.run(taskNewsStepOne, func() {
		r.bindTask(root.key, implementer.token)
		all, active := r.binding(implementer.token)
		if all != 1 || active != 1 {
			r.fail("%s's claim %s holds %d task launches, %d of them active, want the one active launch the proof inserted", implementer.name(), implementer.token, all, active)
		}
		if all, _ := r.binding(architect.token); all != 0 {
			r.fail("%s's claim holds %d task launches, want none", architect.name(), all)
		}
		r.held("%s's claim %s holds one task launch with ended_at null (inserted as newsReconcileRig.launch does), and %s's claim none",
			implementer.name(), implementer.token, architect.name())
	})

	var news versionNewsPrompt
	var sent supervise.Delivery
	r.run(taskNewsStepTwo, func() {
		r.setMode(architect.token, taskNewsHold)
		before := r.told(root.key, record.AudienceHolder)
		mark, markID := time.Now(), r.outboxMark()
		r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
		r.approve(tree.spec, 2)
		r.awaitSteps(tree, "the gate of "+root.key+" open at version 2", func(views map[record.DesignStep]api.GatedStepView) bool {
			view := views[record.DesignStepSpec]
			return view.Status == api.GatedStepApproved && view.CurrentVersion == 2
		})
		r.held("the person's approval of version 2 of %s's spec opened the gate at version 2", root.key)
		r.await("the settlement of version 2's news: the architect's prompt, the worker's news-only start or the seam's line", versionNewsWait, func() (bool, string) {
			starts, _ := r.newsStarts(claim.RoleImplementer, root.key, markID)
			seam := len(taskNewsLogged(r.d, taskNewsSeamLine, map[string]string{"claim": string(implementer.token)}))
			prompts := len(architect.since(mark))
			return starts > 0 || seam > 0 || prompts > 0, fmt.Sprintf("%d news-only starts of the worker, %d seam lines, %d prompts to the architect", starts, seam, prompts)
		})
		if starts, payloads := r.newsStarts(claim.RoleImplementer, root.key, markID); starts != 0 {
			r.fail("the daemon queued %d news-only supervise starts for %s, whose claim holds an active task binding, want none: %s",
				starts, implementer.name(), payloads)
		}
		if legacy := taskNewsLogged(r.d, taskNewsLegacyLine, map[string]string{"issue": root.key, "role": string(claim.RoleImplementer)}); len(legacy) != 0 {
			r.fail("the daemon logged a legacy news-only start of %s: %s", implementer.name(), strings.Join(legacy, "; "))
		}
		r.held("outbox_written holds no supervise row with news=true for role %s of tree %s since the approval, and the daemon logged no %q for it",
			claim.RoleImplementer, root.key, taskNewsLegacyLine)
		var seam []string
		r.await("the seam's line naming "+string(implementer.token), liveSettle, func() (bool, string) {
			seam = taskNewsLogged(r.d, taskNewsSeamLine, map[string]string{"claim": string(implementer.token)})
			return len(seam) > 0, fmt.Sprintf("%d such lines", len(seam))
		})
		r.held("the daemon log holds the seam's line naming the claim: %s", seam[0])
		if all, active := r.binding(implementer.token); all != 1 || active != 1 {
			r.fail("after the settlement %s's claim holds %d task launches, %d active, want its one active launch", implementer.name(), all, active)
		}
		news = architect.awaitPrompt("the architect's news start", mark)
		r.quiet([]*versionNewsClaimant{implementer}, mark, news.at.Add(liveSettle))
		r.held("%s's connection was sent nothing from the approval to %s after the architect's news arrived", implementer.name(), liveSettle)
		after := r.told(root.key, record.AudienceHolder)
		// The gate's opening at version 2 marks its opening owed to each holder (opening_owed), which owes more, not
		// less; what a delivery credits is the versions, so those must not move.
		if !reflect.DeepEqual(taskNewsToldVersions(after), taskNewsToldVersions(before)) || len(after) == 0 || !taskNewsToldBelow(after, 2) {
			r.fail("%s's holder told rows are %+v after the settlement (before it %+v), want their versions unchanged and below version 2 of the spec, owed",
				root.key, after, before)
		}
		r.held("%s's holder told rows hold the versions %v after the settlement, as before it, below the approved version 2: the news stays owed (rows %+v)",
			root.key, taskNewsToldVersions(after), after)
	})

	r.run(taskNewsStepThree, func() {
		send := r.sendOf(architect.token, news.delivery, time.Time{})
		if !versionNewsNamesVersion(news.message, 2) {
			r.fail("%s's news start names %q, want version 2: %q", architect.name(), versionNewsFirstLine(news.message), news.message)
		}
		r.note("%s was prompted (delivery %s), the store holding pending %s at the send:\n%s", architect.name(), news.delivery, taskNewsPending(send.pending), news.message)
		r.await(architect.name()+"'s acknowledged send recorded with its carried copy", versionNewsWait, func() (bool, string) {
			held := r.storedPending(architect.token)
			if held == nil {
				return false, "no pending"
			}
			sent = *held
			return sent.ID == news.delivery && len(sent.Carried) > 0, taskNewsPending(held)
		})
		if !sent.ConfirmedAt.IsZero() {
			r.fail("%s's news start %s was confirmed at %s, want no confirmation: its agent began no turn", architect.name(), sent.ID, sent.ConfirmedAt)
		}
		deadline := time.Now().Add(liveSettle)
		for time.Now().Before(deadline) {
			served := r.d.claim(architect.token)
			if served.InTurn || served.State == string(supervise.StateWorking) {
				r.fail("%s is served %s (inTurn %t), want no turn: its agent acked the prompt and began none", architect.name(), served.State, served.InTurn)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if r.turnStartRecorded(architect.token, news.at) {
			r.fail("the store records a turn start of %s after its news start was sent", architect.name())
		}
		if held := r.storedPending(architect.token); held == nil || held.ID != sent.ID || !held.ConfirmedAt.IsZero() {
			r.fail("%s's pending after %s is %s, want %s still unconfirmed", architect.name(), liveSettle, taskNewsPending(held), sent.ID)
		}
		told := r.told(root.key, record.AudienceArchitect)
		if taskNewsToldReaches(told, 2) {
			r.fail("%s's architect told rows read %+v while its version-2 prompt stands unconfirmed, want them below version 2", root.key, told)
		}
		r.held("%s got its news start %s naming version 2; its agent acked it and began no turn for %s: the claim is not working, no turn start is recorded, "+
			"and the stored pending is unconfirmed with its carried copy set (%d bytes); the architect told rows stay %+v", architect.name(), sent.ID, liveSettle, len(sent.Carried), told)
	})

	restarted := time.Time{}
	r.run(taskNewsStepFour, func() {
		seamBefore := len(taskNewsLogged(r.d, taskNewsSeamLine, map[string]string{"claim": string(implementer.token)}))
		r.newVersion(tree, record.DesignStepSpec, versionNewsDesignAgain, taskNewsDesignThird, 3)
		r.approve(tree.spec, 3)
		r.awaitSteps(tree, "the gate of "+root.key+" open at version 3", func(views map[record.DesignStep]api.GatedStepView) bool {
			view := views[record.DesignStepSpec]
			return view.Status == api.GatedStepApproved && view.CurrentVersion == 3
		})
		r.held("the person's approval of version 3, which changed the Design section again, opened the gate at version 3")
		r.await("the settlement of version 3's news: the seam's line naming the worker again", versionNewsWait, func() (bool, string) {
			seam := len(taskNewsLogged(r.d, taskNewsSeamLine, map[string]string{"claim": string(implementer.token)}))
			return seam > seamBefore, fmt.Sprintf("%d seam lines, %d before the approval", seam, seamBefore)
		})
		held := r.storedPending(architect.token)
		if held == nil || held.ID != sent.ID || !held.ConfirmedAt.IsZero() {
			r.fail("before the stop %s's pending is %s, want its news start %s still held and unconfirmed", architect.name(), taskNewsPending(held), sent.ID)
		}
		told := r.told(root.key, record.AudienceArchitect)
		if taskNewsToldReaches(told, 3) {
			r.fail("before the stop %s's architect told rows read %+v, want them below version 3: no prompt carrying it was confirmed", root.key, told)
		}
		r.held("the settlement of version 3 logged the seam's line for the worker again; %s's news start %s stays held and unconfirmed (%s); the architect told rows read %+v",
			architect.name(), sent.ID, taskNewsPending(held), told)
		r.setMode(architect.token, taskNewsRead)
		r.d.stop()
		r.note("stopped the daemon")
		rebindHeldPorts(r.t, &r.cfg)
		restarted = time.Now()
		r.startDaemon()
		r.note("booted the daemon again on the same store %s, broker and Dispatch", r.cfg.Project)
		architect, implementer = r.reconnect(architect), r.reconnect(implementer)
		r.held("the daemon restarted on the same store, and both claims' connections said hello again")
	})

	r.run(taskNewsStepFive, func() {
		prompt := architect.awaitPrompt("the held news start sent again after the restart", restarted)
		send := r.sendOf(architect.token, prompt.delivery, restarted)
		r.note("after the restart %s was prompted (delivery %s), the store holding pending %s at the send:\n%s",
			architect.name(), prompt.delivery, taskNewsPending(send.pending), prompt.message)
		if prompt.delivery != sent.ID {
			r.fail("after the restart %s was sent delivery %s, want its held news start %s sent again", architect.name(), prompt.delivery, sent.ID)
		}
		if send.pending == nil || send.pending.ID != sent.ID {
			r.fail("at the send after the restart the store held pending %s, want %s", taskNewsPending(send.pending), sent.ID)
		}
		if taskNewsSameNews(send.pending.News, sent.News) || !versionNewsNamesVersion(prompt.message, 3) {
			r.fail("the start sent again carries the news it carried before the restart, or names no version 3: %q", prompt.message)
		}
		if taskNewsToldReaches(send.told, 3) {
			r.fail("at the send after the restart, before the agent answered it, %s's architect told rows read %+v, want them below version 3", root.key, send.told)
		}
		r.held("the held start %s was sent again after the restart, its news read again: it names version 3, and its stored news differs from the news the acked send carried",
			sent.ID)
		var confirmed supervise.Delivery
		r.await("the confirmation of the start the agent read", versionNewsWait, func() (bool, string) {
			held := r.storedPending(architect.token)
			if held == nil {
				return false, "no pending"
			}
			confirmed = *held
			return held.ID == sent.ID && !held.ConfirmedAt.IsZero(), taskNewsPending(held)
		})
		switch {
		case taskNewsSameNews(confirmed.Carried, sent.Carried) && len(confirmed.Carried) > 0:
			r.fail("once confirmed, %s's pending %s carries the copy of the prompt acked before the restart (%s), the old news", architect.name(), confirmed.ID, confirmed.Carried)
		case len(confirmed.Carried) > 0 && !taskNewsSameNews(confirmed.Carried, send.pending.News):
			r.fail("once confirmed, %s's pending %s carries %s, want nothing or the news of the prompt the agent read, %s", architect.name(), confirmed.ID, confirmed.Carried, send.pending.News)
		}
		carried := "nothing"
		if len(confirmed.Carried) > 0 {
			carried = "the news of the prompt the agent read"
		}
		r.held("once a turn confirmed %s (at %s), its stored carried copy is %s (%d bytes), never the %d-byte copy of the prompt acked before the restart",
			confirmed.ID, confirmed.ConfirmedAt.UTC().Format(time.RFC3339Nano), carried, len(confirmed.Carried), len(sent.Carried))
		r.endReadTurn(architect, send)
		told := r.told(root.key, record.AudienceArchitect)
		if taskNewsToldReaches(told, 3) && (len(confirmed.Carried) == 0 || !taskNewsSameNews(confirmed.Carried, send.pending.News)) {
			r.fail("after the turn %s's architect told rows read %+v, version 3, where the confirmed prompt's credited copy is %d bytes, not version 3's news",
				root.key, told, len(confirmed.Carried))
		}
		r.held("after the confirmed turn ended, the architect told rows read %+v: version 3 is marked told only if the confirmed prompt carried it", told)
		if starts, payloads := r.newsStarts(claim.RoleImplementer, root.key, started); starts != 0 {
			r.fail("across the run the daemon queued %d news-only supervise starts for %s, want none: %s", starts, implementer.name(), payloads)
		}
		if after := r.told(root.key, record.AudienceHolder); !taskNewsToldBelow(after, 3) {
			r.fail("after the restart %s's holder told rows are %+v, want them below version 3: the worker's news stays owed", root.key, after)
		}
		r.held("across both approvals and the restart, %s was queued no news-only start, and its news stays owed", implementer.name())
	})
}

func (r *taskNewsLive) boot() {
	t := r.t
	t.Helper()
	r.running = "setup"
	cfg := workflowConfig(t, r.natsURL)
	cfg.Project = "AV" + randomSuffix(t)[:6]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = 32
	cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	cfg.DispatchURL = r.dispatch.base
	cfg.PostgresDSN = testdb.Database(t, "legion_version_news")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	notices := newNoticeListener()
	envoy := httptest.NewServer(notices)
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	r.liveProof = liveProof{t: t, cfg: cfg, js: r.js, notices: notices, st: st, records: record.NewStore(), project: project}
	r.repo = liveRepo
	r.trees = map[string]*versionNewsTree{}
	r.claimants = map[claim.Token]*versionNewsClaimant{}
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
	r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Task-bound worker news"}, nil)
	r.tree(taskNewsTree, false, false, versionNewsMember{phase.Implementing, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}})
	r.seed()
	r.startDaemon()
	r.note("daemon booted under gates.design: root-issues, project %s, the tree's root on repository %s, dispatch_url %s", cfg.Project, r.repo, r.dispatch.base)
	tree := r.trees[taskNewsTree]
	for _, role := range tree.root().roles {
		r.connect(tree.root(), role)
	}
	for _, role := range tree.root().roles {
		r.claimant(tree.root(), role).awaitStartTaken()
	}
	r.standAtTheirEntries()
}

func (r *taskNewsLive) startDaemon() {
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.pullsGitHub()
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

// connect brings the claim to ready as versionNewsLive.connect does, its connection answered by r.serve.
func (r *taskNewsLive) connect(member *versionNewsIssue, role claim.Role) *versionNewsClaimant {
	t := r.t
	t.Helper()
	token := r.token(member.key, role)
	r.await("the launch of "+string(token), versionNewsWait, func() (bool, string) {
		calls := r.rt.Calls()
		return r.launches(token, calls) > 0, fmt.Sprintf("%d launches of it, %d calls in all", r.launches(token, calls), len(calls))
	})
	launch := lastLaunch(t, r.rt, token)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	session := fmt.Sprintf("ses_%s_%s", strings.ToLower(member.key), role)
	c := &versionNewsClaimant{r: r.versionNewsLive, token: token, tree: member.tree, issue: member.key, role: role, session: session,
		sh: dialShim(t, address, launch.BootToken), arrived: make(chan struct{}, 1)}
	r.await("the shim of "+string(token)+" connected", versionNewsWait, func() (bool, string) {
		served, stored := r.d.claim(token), storedClaimState(t, r.st.Pool(), token)
		return claimHeldIn(served, supervise.StateShimConnected, func() supervise.ClaimState { return stored }),
			fmt.Sprintf("served %s (inTurn %t), stored %s", served.State, served.InTurn, stored)
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl", AgentID: session, PluginContract: versionNewsPluginContract(),
	}, false)
	if status != http.StatusOK {
		r.fail("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		r.fail("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	d, st := r.d, r.st
	c.sh.serve(func() { r.serve(c, d, st) })
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.fail("ready %s = %d %s, want 204", token, status, body)
	}
	r.claimants[token] = c
	return c
}

// reconnect dials the claim's process again after a restart, with the boot token of its last launch, as
// parent_waits_restart_live_test.go's liveSession.reconnect does, and answers it by r.serve.
func (r *taskNewsLive) reconnect(old *versionNewsClaimant) *versionNewsClaimant {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &versionNewsClaimant{r: r.versionNewsLive, token: old.token, tree: old.tree, issue: old.issue, role: old.role, session: old.session,
		secret: old.secret, sh: dialShimUntilAcked(t, address, lastLaunch(t, r.rt, old.token).BootToken), arrived: make(chan struct{}, 1)}
	d, st := r.d, r.st
	c.sh.serve(func() { r.serve(c, d, st) })
	r.claimants[c.token] = c
	return c
}

func (r *taskNewsLive) setMode(token claim.Token, mode taskNewsMode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modes[token] = mode
}

func (r *taskNewsLive) mode(token claim.Token) taskNewsMode {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.modes[token]
}

// serve answers the connection as versionNewsClaimant.serve does, except in the claim's hold and read modes.
func (r *taskNewsLive) serve(c *versionNewsClaimant, d *daemon, st *store.Store) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := c.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			c.mu.Lock()
			streaming := c.turn || c.promptTurn
			c.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			mode := r.mode(c.token)
			if mode == taskNewsAuto {
				c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
				c.mu.Lock()
				var before, done chan struct{}
				if !c.turn && !c.promptTurn {
					before, done = c.promptDone, make(chan struct{})
					c.promptDone = done
					c.promptTurn = true
				}
				c.prompts = append(c.prompts, versionNewsPrompt{at: time.Now(), delivery: f.DeliveryID, message: f.Message})
				c.mu.Unlock()
				r.arrived(c)
				if done != nil {
					c.sh.serving.Add(1)
					go c.workPrompt(ctx, d, st, f, before, done)
				}
				continue
			}
			r.keepSend(ctx, st, c, f)
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			if mode == taskNewsRead {
				c.mu.Lock()
				c.promptTurn = true
				c.mu.Unlock()
				c.send(shimwire.AgentStart{DeliveryID: f.DeliveryID})
			}
			r.arrived(c)
		}
	}
}

func (r *taskNewsLive) arrived(c *versionNewsClaimant) {
	select {
	case c.arrived <- struct{}{}:
	default:
	}
}

// keepSend reads the claim's stored pending as the prompt arrives, before the connection answers it, then records
// the prompt where awaitPrompt reads it.
func (r *taskNewsLive) keepSend(ctx context.Context, st *store.Store, c *versionNewsClaimant, f shimwire.Prompt) {
	reading, cancel := context.WithTimeout(ctx, 30*time.Second)
	held, found, err := st.ReadClaim(reading, c.token)
	cancel()
	send := taskNewsSend{at: time.Now(), prompt: f.ID, delivery: f.DeliveryID, err: err}
	switch {
	case err == nil && !found:
		send.err = fmt.Errorf("the store holds no claim %s", c.token)
	case err == nil && held.Pending != nil:
		pending := *held.Pending
		send.pending = &pending
	}
	if send.err == nil && c.role == claim.RoleArchitect {
		reading, cancel := context.WithTimeout(ctx, 30*time.Second)
		send.told, send.err = toldRows(reading, st.Pool(), c.issue, record.AudienceArchitect)
		cancel()
	}
	r.mu.Lock()
	r.seen[c.token] = append(r.seen[c.token], send)
	r.mu.Unlock()
	c.mu.Lock()
	c.prompts = append(c.prompts, versionNewsPrompt{at: send.at, delivery: f.DeliveryID, message: f.Message})
	c.mu.Unlock()
}

func (r *taskNewsLive) sendOf(token claim.Token, delivery string, after time.Time) taskNewsSend {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, send := range r.seen[token] {
		if send.delivery == delivery && send.at.After(after) {
			if send.err != nil {
				r.fail("reading the stored pending of %s at the send of %s failed: %v", token, delivery, send.err)
			}
			return send
		}
	}
	r.fail("no send of delivery %s to %s after %s was read", delivery, token, after.UTC().Format(time.RFC3339Nano))
	return taskNewsSend{}
}

// endReadTurn ends the turn a read connection began for send, as versionNewsClaimant.workPrompt ends one.
func (r *taskNewsLive) endReadTurn(c *versionNewsClaimant, send taskNewsSend) {
	r.t.Helper()
	r.await(c.name()+" in its turn", versionNewsWait, func() (bool, string) {
		served := r.d.claim(c.token)
		return claimHeldIn(served, supervise.StateWorking, nil), fmt.Sprintf("served %s (inTurn %t)", served.State, served.InTurn)
	})
	replies, cancel := replyContext(r.t)
	err := c.reportActivity(replies, r.d)
	cancel()
	if err != nil {
		r.fail("%s could not report turn-end activity: %v", c.name(), err)
	}
	c.mu.Lock()
	c.promptTurn = false
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
	c.send(shimwire.PromptResult{ID: send.prompt, AgentInvoked: true})
	r.await(c.name()+" out of its turn", versionNewsWait, func() (bool, string) {
		served := r.d.claim(c.token)
		return !served.InTurn, fmt.Sprintf("served %s (inTurn %t)", served.State, served.InTurn)
	})
}

// settle waits until each claim holds no task and its connection no open prompt turn.
func (r *taskNewsLive) settle(claimants ...*versionNewsClaimant) {
	r.t.Helper()
	time.Sleep(liveSettle)
	for _, c := range claimants {
		r.await(c.name()+" at rest", versionNewsWait, func() (bool, string) {
			c.mu.Lock()
			open := c.promptDone != nil || c.promptTurn
			c.mu.Unlock()
			pending := r.d.claim(c.token).Pending
			return !open && pending == nil, fmt.Sprintf("open prompt turn %t, pending %v", open, pending != nil)
		})
	}
	r.note("%s are at rest: no task held, no prompt turn open", versionNewsNames(claimants))
}

func (r *taskNewsLive) bindTask(issue string, token claim.Token) {
	r.t.Helper()
	if err := seedTransact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
			select $1, 'news-binding', gen_random_uuid(), 1, $2, team_run from task_issue_custody where issue = $1`, issue, string(token))
		return err
	}); err != nil {
		r.fail("give %s a task launch on %s: %v", token, issue, err)
	}
}

func (r *taskNewsLive) binding(token claim.Token) (all, active int) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*), count(*) filter (where ended_at is null)
		from task_agent_launches where claim_token = $1`, string(token)).Scan(&all, &active); err != nil {
		r.fail("read the task launches of %s: %v", token, err)
	}
	return all, active
}

func (r *taskNewsLive) outboxMark() int64 {
	r.t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox_written`).Scan(&id); err != nil {
		r.fail("read the last outbox row written: %v", err)
	}
	return id
}

// newsStarts counts the news-only supervise starts written for role in tree after the outbox row after.
func (r *taskNewsLive) newsStarts(role claim.Role, tree string, after int64) (int, string) {
	r.t.Helper()
	var count int
	var payloads string
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*), coalesce(string_agg(payload::text, ' | '), '')
		from outbox_written where id > $1 and kind = $2 and coalesce((payload->>'news')::boolean, false)
		and payload->>'role' = $3 and payload->>'tree' = $4`, after, string(record.OutboxKindSupervise), string(role), tree).Scan(&count, &payloads); err != nil {
		r.fail("read the news-only starts written for the %s of %s: %v", role, tree, err)
	}
	return count, payloads
}

func (r *taskNewsLive) told(issue string, audience record.DesignAudience) []taskNewsTold {
	r.t.Helper()
	rows, err := toldRows(context.Background(), r.st.Pool(), issue, audience)
	if err != nil {
		r.fail("%v", err)
	}
	return rows
}

func toldRows(ctx context.Context, pool *store.Pool, issue string, audience record.DesignAudience) ([]taskNewsTold, error) {
	var encoded string
	if err := pool.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('versions', versions, 'opening_owed', opening_owed)
		order by versions::text, opening_owed), '[]'::jsonb)::text from design_news_told where issue = $1 and audience = $2`, issue, string(audience)).Scan(&encoded); err != nil {
		return nil, fmt.Errorf("read the %s told rows of %s: %w", audience, issue, err)
	}
	var rows []taskNewsTold
	if err := json.Unmarshal([]byte(encoded), &rows); err != nil {
		return nil, fmt.Errorf("decode the %s told rows of %s (%s): %w", audience, issue, encoded, err)
	}
	return rows, nil
}

func (r *taskNewsLive) storedPending(token claim.Token) *supervise.Delivery {
	r.t.Helper()
	held, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		r.fail("read the stored claim %s: found %t, %v", token, found, err)
	}
	return held.Pending
}

// taskNewsToldBelow reports whether each told row holds the spec at a version below want.
func taskNewsToldBelow(rows []taskNewsTold, want int) bool {
	for _, row := range rows {
		if row.Versions[string(record.DesignStepSpec)] >= want {
			return false
		}
	}
	return true
}

// taskNewsToldReaches reports whether any told row holds the spec at version want or later.
func taskNewsToldReaches(rows []taskNewsTold, want int) bool {
	return !taskNewsToldBelow(rows, want)
}

// taskNewsToldVersions returns the versions of each told row, in the rows' order.
func taskNewsToldVersions(rows []taskNewsTold) []map[string]int {
	versions := make([]map[string]int, len(rows))
	for i, row := range rows {
		versions[i] = row.Versions
	}
	return versions
}

func taskNewsSameNews(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func taskNewsPending(p *supervise.Delivery) string {
	if p == nil {
		return "none"
	}
	confirmed := "unconfirmed"
	if !p.ConfirmedAt.IsZero() {
		confirmed = "confirmed " + p.ConfirmedAt.UTC().Format(time.RFC3339Nano)
	}
	delivered := "unsent"
	if !p.DeliveredAt.IsZero() {
		delivered = "delivered " + p.DeliveredAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%s (%s, %s, news-only %t, news %s, carried %s)", p.ID, delivered, confirmed, p.NewsOnly, taskNewsBytes(p.News), taskNewsBytes(p.Carried))
}

func taskNewsBytes(b []byte) string {
	if len(b) == 0 {
		return "none"
	}
	if len(b) > 240 {
		return fmt.Sprintf("%s… (%d bytes)", b[:240], len(b))
	}
	return string(b)
}

// taskNewsLogged returns the lines of the daemon's log whose message is msg and whose attributes hold match.
func taskNewsLogged(d *daemon, msg string, match map[string]string) []string {
	var found []string
	for line := range strings.Lines(d.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != msg {
			continue
		}
		matched := true
		for key, want := range match {
			if got, ok := entry[key]; !ok || fmt.Sprint(got) != want {
				matched = false
			}
		}
		if matched {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found
}
