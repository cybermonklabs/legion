package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerchains"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// answering owns the engine, the loop and its hand-off consumer.
type answering struct {
	handoffs *intake.Handoffs
	loop     *answerloop.Loop
	host     answer.HostOMP
	// start is the starter checkAnswersHost used for the release and attachAnswers gives the engine.
	start  procgroup.Starter
	engine *answer.Engine

	// serve binds the existing API submission service before closing reviewReady.
	reviewReady chan struct{}
	reviews     api.StoppedApprovalSubmitter

	runMu  sync.Mutex
	closed bool
	ctx    context.Context
	cancel context.CancelFunc
}

// checkAnswersHost chooses the starter and checks the release after the image probe, before any
// consumer or machine starts. A failed check leaves no answer loop. Once the loop is on, it logs
// each overlay a role may start on that the daemon's own process cannot read
// (answerchains.UnreadableRoles: the operator's overlays, the role's role_config_files, and the
// files of each arm the project declares that reaches the role) at Warn, with
// answerchains.BootLine's text as its line: a question of that role's stopped agent whose list
// holds the file carries no fallback chains, and the operator learns it here once rather than at
// each question.
func (w *workflowRuntime) checkAnswersHost(ctx context.Context, cfg config.Config, getenv func(string) string, lookup func(string) (string, bool), report bootprobe.ImageReport, options answerLaunchOptions) {
	if cfg.Answers == nil {
		return
	}
	status := newAnswerStatus(cfg)
	start, why, err := options.starter(ctx, *cfg.Answers, lookup)
	if err != nil {
		status.releaseErr = err
		status.logOff(w.log, err)
		return
	}
	status.memoryProbed, status.memoryWhy = cfg.Answers.RunnerSocket == "", why
	status.logMemory(w.log)
	status.host, status.releaseErr = answer.ReadHostOMP(ctx, cfg.OmpInvocation, getenv, start)
	if status.releaseErr != nil {
		status.logOff(w.log, status.releaseErr)
		return
	}
	if status.kubernetes {
		if err := compareAnswerRelease(status.host, report.OmpVersion); err != nil {
			status.logOff(w.log, err)
			return
		}
	}
	w.answers = &answering{host: status.host, start: start, reviewReady: make(chan struct{})}
	declared := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	for _, u := range answerchains.UnreadableRoles(answerOperatorOverlays(cfg), cfg.RoleConfigFiles, cfg.OverlayRoles(), declared) {
		w.log.Warn(answerChainsUnreadable, "role", u.Role, "file", u.File, "why", u.Err.Error(), "line", answerchains.BootLine(u))
	}
}

func (a *answering) run(ctx context.Context, connError func(error) error) error {
	a.runMu.Lock()
	defer a.runMu.Unlock()
	if a.closed {
		return nil
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(a.ctx, cancel)
	defer stop()
	group, running := errgroup.WithContext(running)
	group.Go(func() error {
		if err := a.handoffs.Run(pg.Worker(running, pg.ClassSupervise), a.loop.Receive); err != nil {
			return fmt.Errorf("the answer loop's hand-offs stopped: %w", connError(err))
		}
		return nil
	})
	group.Go(func() error {
		a.loop.Run(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	return group.Wait()
}

func (a *answering) close() {
	a.cancel()
	a.runMu.Lock()
	defer a.runMu.Unlock()
	a.closed = true
	a.engine.Close()
}

// attachAnswers builds the answer loop over its configuration (answersLoop), and under kubernetes
// first installs the shared public leak check its gh tool's guard runs (answersTools), refusing
// the boot only over a cause that is not GitHub's trouble (appTransient). It reports the configured
// tools even when the loop cannot start, as config check does. stop joins the workers before
// closing the engine and tools.
func (w *workflowRuntime) attachAnswers(ctx context.Context, cfg config.Config, p plan, s *supervision, st *store.Store, environ []string) (stop func(), err error) {
	status := newAnswerStatus(cfg)
	if cfg.Answers != nil {
		status.tools = loopToolsOf(p.answers.dispatch, *cfg.Answers)
	}
	status.logTools(w.log)
	if w.answers == nil {
		return func() {}, nil
	}
	client, ok := w.dispatch.(answerloop.Dispatch)
	if !ok {
		return nil, fmt.Errorf("the answer loop: the daemon's Dispatch client (%T) cannot post in an agent's name", w.dispatch)
	}
	dir, err := answerEngineDir(cfg)
	if err != nil {
		return nil, fmt.Errorf("resolve the answer engine's directory: %w", err)
	}
	tools, stopTools, err := w.answersTools(ctx, cfg, p, s.runtime, st, environ)
	if err != nil {
		return nil, fmt.Errorf("the answer loop: %w", err)
	}
	a := w.answers
	engine, err := answer.New(answer.Config{OMP: a.host, Dir: dir, Answers: *cfg.Answers, Environ: environ, Start: a.start, Log: w.log})
	if err != nil {
		stopTools()
		return nil, fmt.Errorf("the answer loop: %w", err)
	}
	runAnswer := w.answerWithChains(cfg, s.runtime, st, dir, environ, engine.Answer)
	loop, err := answerloop.New(w.answersLoop(cfg, p, s, st, client, tools, runAnswer))
	if err != nil {
		engine.Close()
		stopTools()
		return nil, fmt.Errorf("the answer loop: %w", err)
	}
	a.loop = loop
	a.engine = engine
	a.ctx, a.cancel = context.WithCancel(ctx)
	s.answerGate.engine = engine
	attrs := []any{"release", a.host.Release, "invocation", a.host.Invocation, "dir", dir}
	if status.kubernetes {
		attrs = append(attrs, "agents", s.imageReport.OmpVersion)
	}
	status.host = a.host
	line, _ := status.AnswersOMPLine()
	w.log.Info(answersOMPMessage, append(attrs, "line", line)...)
	return func() { a.close(); stopTools() }, nil
}

// answersLoop is the answer loop's configuration over the daemon's store, its Dispatch client
// (client, posting in an agent's name), its Envoy listener, supervision's answer gate, the issue
// record, the gh tool (tools, answersTools'), the dispatch tool where boot found its command
// (answersDispatchTools), the web_search tool where answers configures it (answersWebSearchTools),
// the engine's answer call, the outbox rows that wake a released agent (releasedWakes) and the
// project's pause flag. The loop and the conversation backfill use the same pgx URL.
func (w *workflowRuntime) answersLoop(cfg config.Config, p plan, s *supervision, st *store.Store, client answerloop.Dispatch, tools ghTools, runAnswer func(context.Context, answer.Request) (answer.Reply, error)) answerloop.Config {
	// The loop reads the flag the machines read (supervise.Deps.Paused): while the project is
	// paused its answers' tools refuse every write, and a model call the provider fails keeps its
	// question for the resume, whose poke takes it (projectPause.Resumed). A daemon that holds no
	// pause leaves it never paused.
	var paused func() bool
	if w.pauses != nil {
		paused = func() bool {
			_, on := w.pauses.service.Paused()
			return on
		}
	}
	loop := answerloop.Config{
		Project: p.project, SessionTableURL: p.answers.sessionTableURL,
		Answers: *cfg.Answers, Store: st, Dispatch: client,
		Envoy: p.listener.publisher(cfg.EnvoyURL), Gate: s.answerGate,
		Issues: recordFacts{w}, Tools: tools, DispatchTools: answersDispatchTools(cfg, p.answers.dispatch, p.answerDelegations, st, w.log),
		WebSearchTools: answersWebSearchTools(*cfg.Answers, st, w.log),
		PassOn:         controllerPassOn{pool: w.pool, records: w.records, now: time.Now, log: w.log},
		Decisions:      routedDecisions{outbox: w.outbox, now: time.Now, log: w.log},
		Wakes:          releasedWakes{outbox: w.outbox, now: time.Now, log: w.log},
		AppID: func(ctx context.Context, issue string, role claim.Role) string {
			// A role that neither the deployment nor the issue's plan defines acts as no App, and a
			// plan that cannot be read names none; its id is then none.
			switch app, err := w.roleApps.Of(ctx, issue, role); {
			case err != nil:
				return ""
			case app == appauth.Implement:
				return cfg.GitHubApps.Implement.AppID
			default:
				return cfg.GitHubApps.Review.AppID
			}
		},
		Answer: runAnswer, Paused: paused, Now: time.Now, Log: w.log,
	}
	if cfg.DispatchTokenBroker {
		loop.ReplyDispatch = func(session string) answerloop.Dispatch {
			return dispatch.New(cfg.DispatchURL, p.answerDelegations.transport(session), dispatch.Logs(w.log))
		}
		if cfg.ListenerPresentsBrokerToken() {
			loop.ReplyEnvoy = func(session string) answerloop.Envoy {
				return notify.NewWithTransport(cfg.EnvoyURL, p.answerDelegations.transport(session))
			}
		}
	}
	return loop
}

// answersTools is the answer loop's gh tool (ghTools): the daemon's host every answer opens under,
// with the bounds of cfg's answers, and stop, which ends the check's install where it still runs
// (installAnswersLeakCheck). The shared public leak check the host names, which the tool hands
// the guard at every call (ghtool.Host.LeakCheck), comes from one place per runtime and from
// nowhere else:
//
//   - Under kubernetes, where boot read the deployment's setting and the pin (answersLeakCheck), it
//     is the copy the daemon installs at that pin from the setting's repository through rt's
//     reader, which only the Agent Sandbox runtime holds and which every pod's launcher is pushed
//     the check through, held to the setting's manifest digest (installAnswersLeakCheck). A
//     Kubernetes daemon's environment holds none of the three places a check is resolved from.
//   - Under tmux it is the machine's own check, resolved at each call in the daemon's own
//     environment, the one the host names (ghtool.MachineLeakCheck), as the tmux runtime
//     resolves a pane's at each launch (runtime/tmux's resolveLeakCheck): an operator's machine
//     installs, moves and republishes the check while the daemon runs. Boot refused a machine
//     that carried none (answersLeakCheck); a call made once it carries none is refused with the
//     setup failure naming the missing check.
//
// Under either runtime the host carries the setting's manifest digest, which the guard is told as
// leakguard.CheckerVar and holds the check to, as a pane's and a pod's guard do: a check of another
// digest refuses the call (ghtool.Host.LeakCheckManifestSHA256). A tmux deployment that names no
// setting tells the guard none, and its machine's check runs as it is.
//
// Under either runtime the host carries the deployment's private-name rule file, the bytes boot
// read and compiled and every launch carries as the launch secret leakguard.RulesSecret
// (launchSecrets, readBoot), which each answer writes into a file of its own and names to the
// guard as leakguard.RulesFileVar (ghtool.Host.PrivateNameRules), as a role's runtime does with
// that secret: a write the loop makes for a stopped agent is refused by the rules a running
// agent's write is refused by, which are the rules the outbox's branch create runs
// (plan.privateNameRules). A deployment that names no rule file hands the host none, and the
// loop's guard runs no private-name rule, as no role's does.
func (w *workflowRuntime) answersTools(ctx context.Context, cfg config.Config, p plan, rt runtime.Runtime, st *store.Store, environ []string) (ghTools, func(), error) {
	legion, err := os.Executable()
	if err != nil {
		return ghTools{}, nil, fmt.Errorf("resolve this daemon's executable for the gh tool's wrapper: %w", err)
	}
	// environ is the daemon's own environment, which the guard runs the check and its own
	// visibility read in (ghtool.Host), and which a tmux daemon's check is resolved in.
	var check ghtool.LeakChecker = ghtool.MachineLeakCheck{Environ: environ}
	stop := func() {}
	if tag := p.answers.leakCheckTag; tag != "" {
		sandboxed, ok := rt.(*sandbox.Runtime)
		if !ok {
			return ghTools{}, nil, fmt.Errorf("a Kubernetes daemon installs the gh tool's shared public leak check through the Agent Sandbox runtime's reader, not %T's", rt)
		}
		installed, stopInstall, err := installAnswersLeakCheck(ctx, cfg.StateDir, tag, cfg.LeakCheck, sandboxed.LeakCheck(), w.callBounds().retry, w.log)
		if err != nil {
			return ghTools{}, nil, err
		}
		check, stop = installed, stopInstall
	} else {
		w.log.Info("answers: the gh tool's leak guard runs the machine's shared public leak check, resolved at each call", "check", p.answers.leakCheck)
	}
	// Reads keep the live role's installation and rename routing, at read-only permissions.
	// The answer does not update the launch and drift ledgers.
	served, renames := p.repositories.servesRepository, cfg.RepositoryRenames
	submitApproval, lookupApproval := w.answerApprovalRoutes(st)
	host := ghtool.Host{
		GH: p.answers.gh, Git: p.tools["git"], Legion: legion, StateDir: cfg.StateDir,
		LeakCheck: check, LeakCheckManifestSHA256: cfg.LeakCheck.ManifestSHA256, PrivateNameRules: p.secrets[leakguard.RulesSecret], Environ: environ,
		Credential:     appauth.GitHubReadCredential(w.apps, served, renames, w.roleApps, w.log),
		SubmitApproval: submitApproval,
		LookupApproval: lookupApproval,
		Calls:          st, Log: w.log, Now: time.Now,
	}
	if source, ok := w.apps.(appauth.RepositoryWriteTokens); ok {
		host.WriteCredential = func(ctx context.Context, app appauth.AppRole, repo ghrepo.Repository) (appauth.Lease, error) {
			return source.RepositoryWriteToken(ctx, app, renames.Serving(repo, served))
		}
	}
	return ghTools{host: host, bounds: cfg.Answers.Bounds}, stop, nil
}

func (w *workflowRuntime) answerApprovalRoutes(st *store.Store) (
	submit func(context.Context, ghtool.Agent, string, int, string) (int64, error),
	lookup func(context.Context, ghtool.Agent, string, int, string, time.Time) (int64, error),
) {
	a := w.answers
	target := func(ctx context.Context, agent ghtool.Agent) (store.AgentConversation, error) {
		if a == nil || a.reviewReady == nil || st == nil {
			return store.AgentConversation{}, errors.New("the daemon's review submission service is unavailable")
		}
		select {
		case <-a.reviewReady:
		case <-ctx.Done():
			return store.AgentConversation{}, ctx.Err()
		}
		conv, ok, err := st.AgentConversation(ctx, agent.Session)
		if err != nil {
			return store.AgentConversation{}, fmt.Errorf("read the stopped reviewer's conversation: %w", err)
		}
		if !ok || conv.Issue != agent.Issue || conv.Project != w.projectID || conv.Role != agent.Role || conv.Token == "" {
			return store.AgentConversation{}, errors.New("the recorded conversation does not match the stopped answer")
		}
		return conv, nil
	}
	request := func(agent ghtool.Agent, repo string, number int, body string) api.ReviewSubmitRequest {
		return api.ReviewSubmitRequest{Event: record.ReviewApprove, Head: agent.Head, Body: body,
			PullRequest: &api.ReviewPullRequest{Repo: repo, Number: number}}
	}
	submit = func(ctx context.Context, agent ghtool.Agent, repo string, number int, body string) (int64, error) {
		conv, err := target(ctx, agent)
		if err != nil {
			return 0, err
		}
		reply, err := a.reviews.SubmitStoppedApproval(ctx, conv.Issue, conv.Token, conv.Session, request(agent, repo, number, body))
		return reply.ReviewID, err
	}
	lookup = func(ctx context.Context, agent ghtool.Agent, repo string, number int, body string, started time.Time) (int64, error) {
		conv, err := target(ctx, agent)
		if err != nil {
			return 0, err
		}
		reply, err := a.reviews.LookupStoppedApproval(ctx, conv.Issue, conv.Token, conv.Session, request(agent, repo, number, body), started)
		return reply.ReviewID, err
	}
	return submit, lookup
}

// installAnswersLeakCheck is the shared public leak check a Kubernetes daemon's gh tool runs before
// every call: the copy reader serves at tag, the pin boot read (answersLeakCheck), from the
// repository setting names (leakguard.Setting.Repository), held to setting's manifest digest and
// installed under stateDir (ghtool.LeakCheck.Install). reader is the Sandbox runtime's own
// (sandbox.Runtime.LeakCheck), the one reader of setting every pod's launcher is pushed the check
// through (leakCheckSource), so the daemon reads a tag once for both. nil is a daemon with no
// GitHub App to read the check with, refused as the runtime refuses the start of such a daemon's
// pods.
//
// The boot makes one try of the install (ghtool.LeakCheck.Install). A cause that is not GitHub's
// trouble refuses the boot, read by the boot App mint's own predicate (appTransient) over the
// reader's failures as transientReads reports them: a tarball read answered 404, a 403 that is no
// rate limit, or a 401 where the reader cannot forget its token, a tarball that does not pack or
// misses a file of the manifest, a tag the reader refuses, GitHub refusing the narrowing of the
// read's token, an App with no installation on the check's owner, any other mint failure GitHub
// did not report as its own trouble, a served check whose manifest digest is not setting's, which
// a pod built under setting is pushed none of either (runtime/sandbox's serveLeakCheck), and a
// failed install of what was read, the `--help` run of a check that does not answer among them.
// GitHub's trouble is waited out, as the boot waits it out (run's boot rule): the transport
// failing, the read's bound passing, an HTTP 5xx answer, GitHub's rate limit (a 429 or a
// rate-limited 403), a 401 to a token the reader then forgets, so the next try mints a fresh one,
// and a mint GitHub failed so. The check is then answered not installed, so the gh tool refuses
// each call with the setup failure naming the pin and the last try's cause (ghtool.LeakCheck), and
// the install is tried again in the background on backoff, the daemon's App-call retry
// (callBounds; 5 s doubling to 30 s in production),
// each failed try logged with its cause and the wait before the next, until one lands, one meets a
// cause that is not GitHub's trouble, or ctx ends. Such a cause, a manifest digest that is not
// setting's among them, ends the install: it is logged once at Error with the tag, and the gh tool
// refuses every call with it until the daemon's next boot (ghtool.LeakCheck.Stop). stop ends the
// background install and waits for it.
//
// Every boot installs again, over what an earlier boot installed there (leakguard.InstallServed),
// as each new launcher process installs over what its pod's directory held. So a re-pin, which
// moves the worker image's pin and with it the environment of a daemon run from that image, is
// installed by the daemon's next boot, over the copy of the old tag, logging the one line that
// says so.
func installAnswersLeakCheck(ctx context.Context, stateDir, tag string, setting leakguard.Setting, reader sandbox.LeakCheckReader, policy bootprobe.Retry, log *slog.Logger) (*ghtool.LeakCheck, func(), error) {
	if reader == nil {
		return nil, nil, errors.New(leakguard.Cause("the daemon runs with no GitHub App, so it cannot read "+setting.Repository.String(), nil))
	}
	source := transientReads{reader: reader}
	check := ghtool.NewLeakCheck(tag, setting.ManifestSHA256)
	cause := check.Install(ctx, source, stateDir, log)
	switch {
	case cause == nil:
		return check, func() {}, nil
	case ctx.Err() != nil || !appTransient(cause):
		return nil, nil, cause
	}
	installing, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			retry := policy.Delay(n)
			log.Warn("answers: the shared public leak check is not installed, so the gh tool refuses every call until it is; installing it again",
				"tag", tag, "retryIn", retry.String(), "error", cause)
			if backoff.Sleep(installing, retry) != nil {
				return
			}
			cause = check.Install(installing, source, stateDir, log)
			switch {
			case cause == nil || installing.Err() != nil:
				return
			case !appTransient(cause):
				check.Stop(cause)
				log.Error("answers: the shared public leak check cannot be installed, so the gh tool refuses every call until the daemon's next boot; installing it no more",
					"tag", tag, "error", cause)
				return
			}
		}
	}()
	return check, func() { cancel(); <-done }, nil
}

// transientReads is reader as the daemon's own install reads it (installAnswersLeakCheck): a read
// GitHub's trouble failed (leakguard.TransientRead) is reported as an *appauth.TransientError,
// whose text is the read's own cause sentence, so the one predicate the daemon tells GitHub's
// trouble by (appTransient) reads the tarball read as it reads the read's mint, whose own error
// the refusal wraps. leakguard imports nothing of the App's, and the pods' launchers, which the
// same reader serves, read no such line.
type transientReads struct{ reader sandbox.LeakCheckReader }

func (r transientReads) Get(ctx context.Context, tag string) (leakguard.Served, error) {
	served, err := r.reader.Get(ctx, tag)
	if leakguard.TransientRead(err) {
		return served, &appauth.TransientError{Err: err}
	}
	return served, err
}

// recordFacts reads an agent's issue from the daemon's record for the change note: the status
// Dispatch showed, the phase, its pull request as the daemon's GitHub reads last observed it (the
// own pull request of the task that merges, record.Store.MergePullRequestRow, read as its row
// alone since nothing here writes it back), and the repository it works; and, for the gh tool,
// the commit each role's phases row records it completed its round against, which a review the
// agent submits names as the head it read (ghtool.Agent.Head). The issue, its pull request and its
// phases rows are read in one transaction. The repository is the record's, else the one kept for
// the issue at its launch,
// else the one Dispatch resolves the issue to (questionRepository), and its read prepares and
// launches nothing: a question starts no repository cache and adds nothing to what intake hears.
type recordFacts struct{ w *workflowRuntime }

func (r recordFacts) Facts(ctx context.Context, key string) (answerloop.IssueFacts, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	var phases []record.PhaseRow
	if err := store.TransactWith(ctx, r.w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.w.records.Issue(ctx, tx, key); err != nil {
			return err
		}
		if pr, err = r.w.records.MergePullRequestRow(ctx, tx, key); err != nil {
			return err
		}
		phases, err = r.w.records.Phases(ctx, tx, key)
		return err
	}); err != nil {
		return answerloop.IssueFacts{}, err
	}
	repo, err := r.w.questionRepository(ctx, key, issue)
	if err != nil {
		return answerloop.IssueFacts{}, err
	}
	facts := answerloop.IssueFacts{Recorded: issue != nil, Repository: repo}
	if issue != nil {
		facts.DispatchStatus, facts.Phase = issue.DispatchStatus, string(issue.Phase)
	}
	if pr != nil {
		facts.PullRequest = &answerloop.PullRequestFacts{Number: pr.Number, State: string(pr.State), Head: pr.HeadSHA}
	}
	for _, row := range phases {
		if row.HandoffCommit == "" {
			continue
		}
		if facts.HandoffCommits == nil {
			facts.HandoffCommits = map[claim.Role]string{}
		}
		facts.HandoffCommits[row.Role] = row.HandoffCommit
	}
	return facts, nil
}

// ghTools opens the gh tool of one answer (ghtool.Open) under the daemon's host, whose shared
// public leak check is its runtime's (answersTools).
type ghTools struct {
	host   ghtool.Host
	bounds config.AnswerBounds
}

func (g ghTools) Open(ctx context.Context, agent ghtool.Agent, question string) (answerloop.Tool, error) {
	a, err := ghtool.Open(ctx, g.host, agent, question)
	if err != nil {
		return nil, err
	}
	return ghTool{GHTool: answer.GHTool{Answer: a, Bounds: g.bounds}}, nil
}

// ghTool is one answer's gh tool: its calls (ghtool.Run) and its restart lookup (ghtool.Lookup).
type ghTool struct {
	answer.GHTool
}

func (t ghTool) Lookup(ctx context.Context, seq int) (ghtool.Found, error) {
	return ghtool.Lookup(ctx, t.Answer, seq, t.Bounds)
}

func (t ghTool) Close() error { return t.Answer.Close() }

// answersDispatchTools is the answer loop's dispatch tool where boot found the dispatch command
// (answersDispatch). It runs the command against Dispatch under each answer's own delegation
// transport, or with dispatch_token_file in standalone mode. Delegated calls use the active
// runtime's pane dashboard for links, never the bridge the command sends its requests through.
// Where boot found no command the loop offers no dispatch tool.
func answersDispatchTools(cfg config.Config, found dispatchFound, delegations *answerDelegations, st *store.Store, log *slog.Logger) answerloop.DispatchTools {
	if found.dispatch == "" {
		return nil
	}
	host := dispatchtool.Host{
		Dispatch: found.dispatch, BunDir: found.bunDir, URL: cfg.DispatchURL, TokenFile: found.tokenFile, StateDir: cfg.StateDir,
		Bounds: cfg.Answers.Bounds, Calls: st, Log: log, Now: time.Now,
	}
	if cfg.DispatchTokenBroker {
		host.Transport = delegations.transport
		if k := cfg.Runtime.Kubernetes; k != nil {
			host.PublicURL = k.Pod.Env["DISPATCH_PUBLIC_URL"]
		} else if t := cfg.Runtime.Tmux; t != nil {
			host.PublicURL = t.PaneEnv["DISPATCH_PUBLIC_URL"]
		}
	}
	return dispatchTools{host: host}
}

// dispatchTools opens the dispatch tool of one answer (dispatchtool.Open) under the daemon's host,
// for the place the loop posts its reply.
type dispatchTools struct{ host dispatchtool.Host }

func (d dispatchTools) Open(session, question string, place dispatchtool.Place) (answerloop.DispatchTool, error) {
	return dispatchtool.Open(d.host, session, question, place)
}

// answersWebSearchTools is the answer loop's web_search tool where answers offers it
// (config.Answers.WebSearchOff): each answer's searches run on answers.providers.anthropic, on
// answers.web_search.model, priced at its answers.prices entry and answers.web_search's
// price_per_search, under answers.bounds, and are recorded in the daemon's store. Where answers
// offers none it is nil, and the loop offers no web_search tool.
func answersWebSearchTools(answers config.Answers, st *store.Store, log *slog.Logger) answerloop.WebSearchTools {
	if answers.WebSearchOff() != "" {
		return nil
	}
	search := answers.WebSearch
	return webSearchTools{host: websearch.Host{
		Endpoint: answers.Providers[config.AnswerAnthropic], Model: strings.TrimPrefix(search.Model, string(config.AnswerAnthropic)+"/"),
		Price: answers.Prices[search.Model], PricePerSearch: search.PricePerSearch, Bounds: answers.Bounds,
		Calls: st, Log: log, Now: time.Now,
	}}
}

// webSearchTools opens the web_search tool of one answer (websearch.Open) under the daemon's host.
type webSearchTools struct{ host websearch.Host }

func (t webSearchTools) Open(question string) (answer.WebSearch, error) {
	opened, err := websearch.Open(t.host, question)
	if err != nil {
		return nil, err
	}
	return opened, nil
}

// controllerPassOn passes a question to the controller: in one transaction it marks the question
// passed by its id (processed_events, store.QuestionPassedSource) and queues its agent-question
// notice, naming every gh write the question's recorded calls ran (ghtool.Writes), a controller
// notice row the outbox publishes to the controller topic as it does every controller notice, so
// the notice survives a restart, and a restart that finds the question not yet marked passed on
// and calls this again queues nothing more. records wakes the outbox once the transaction commits
// (projectRecords). `legion state` lists the question from the mark (questionsForController).
type controllerPassOn struct {
	pool    *store.Pool
	records record.Store
	now     func() time.Time
	log     *slog.Logger
}

func (p controllerPassOn) PassOn(ctx context.Context, q store.AnswerQuestion, reason answerloop.Reason, origin answerloop.Origin) error {
	queued := false
	// The pass is its own transaction (store.Transact), which runs the commit hook the row's write
	// registers once it commits.
	if err := store.Transact(ctx, p.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := p.records.MarkProcessed(ctx, tx, store.QuestionPassedSource, q.ID)
		if err != nil || !fresh {
			return err
		}
		calls, err := store.AnswerToolCallArgsTx(ctx, tx, []string{q.ID})
		if err != nil {
			return err
		}
		question := &record.AgentQuestion{
			ID: q.ID, Issue: q.Issue, Session: q.Session, Asker: origin.Asker, Ref: origin.Ref,
			Text: record.AgentQuestionText(origin.Text, origin.Ref), Writes: ghtool.Writes(calls[q.ID]),
		}
		if reason == answerloop.Reason(answer.RunnerExitUnknown) {
			question.Claim = string(q.Token)
		}
		row, err := record.NewOutboxRow(q.Issue, record.ControllerNotice{
			Kind: record.AgentQuestionNotice, Role: q.Role, Reason: string(reason), Question: question,
		}, p.now())
		if err != nil {
			return fmt.Errorf("the agent-question notice of %s: %w", q.ID, err)
		}
		queued = true
		return p.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("pass the question %s to the controller: %w", q.ID, err)
	}
	if queued {
		p.log.Info("answers: question passed to the controller", "question", q.ID, "issue", q.Issue, "role", q.Role, "session", q.Session,
			"claim", q.Token, "reason", reason, "asker", origin.Asker, "ref", origin.Ref)
	}
	return nil
}

// questionsForController is the project's questions passed to the controller in the
// api.QuestionsForControllerWindow before now, newest first, at most api.QuestionsForControllerLimit,
// read through tx, each with who asked and where as its recorded hand-off says, and every gh write
// its recorded calls ran (ghtool.Writes). It reads what the state lists of a question and no more
// (store.PassedQuestionsTx, store.AnswerToolCallArgsTx): never a reply, and never a call's result.
// A hand-off that no longer reads names no asker and no ref; the question is listed all the same.
func questionsForController(ctx context.Context, tx pgx.Tx, st *store.Store, project string, now time.Time) ([]api.QuestionForController, error) {
	passed, err := st.PassedQuestionsTx(ctx, tx, project, now.Add(-api.QuestionsForControllerWindow), api.QuestionsForControllerLimit)
	if err != nil || len(passed) == 0 {
		return nil, err
	}
	ids := make([]string, len(passed))
	for i, p := range passed {
		ids[i] = p.ID
	}
	calls, err := store.AnswerToolCallArgsTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	questions := make([]api.QuestionForController, len(passed))
	for i, p := range passed {
		questions[i] = api.QuestionForController{
			ID: p.ID, Issue: p.Issue, Role: p.Role, Session: p.Session, Reason: p.PassReason, PassedAt: p.PassedAt.UTC(),
			Writes: ghtool.Writes(calls[p.ID]),
		}
		if h, err := intake.DecodeHandoff(p.Handoff); err == nil {
			if origin, err := answerloop.ReadOrigin(h); err == nil {
				questions[i].Asker, questions[i].Ref = origin.Asker, origin.Ref
			}
		}
	}
	return questions, nil
}

// decisionPassedSource is the processed_events source the daemon marks a decision passed on under,
// by the decision's id (answerloop.Decision.ID), in the transaction that queues its agent-decision
// notice: the mark is what passes a decision once, across redeliveries and restarts.
const decisionPassedSource = string(record.AgentDecisionNotice)

// routedDecisions passes on a person's decision on an ask a stopped agent opened: in one
// transaction it marks the decision passed by its id and queues one agent-decision notice. The
// notice is an architect notice row when the architect that owns the agent's issue holds its role
// (decisionRoute), which the outbox routes to it as it routes every notice; otherwise a
// controller notice row, so the controller hears the decision nobody in the tree will. A redelivery,
// and a restart's, finds the mark and queues nothing more. outbox's records wake the outbox once the
// transaction commits (projectRecords).
//
// A decision the parked-decision relay carries itself is the one this queues nothing for (relayed): that
// relay tells the controller in its own parked-decision notice and keeps the decision for the
// root's next start. This loop records the decision passed —
// a redelivery and a restart queue nothing later either — and logs the one line that says whose it
// is. What the same message asks the agent is still answered: only the decision is the relay's.
// Decide, the pass of an unreleased agent's decision at its hand-off, reads the relay then
// (relayCarries). A released agent's decision goes to its wake instead, and the loop reads the
// relay once there (Relayed) and keeps the answer with the decision; Pass, the pass of such a
// decision that no session of the claim took after all (the row's passUndelivered, the loop's
// passHeld), goes by that answer and reads the relay no more. The relay acts when the person
// decides, so a tree the relay found running, which it sent nothing for, and whose root has gone
// to the backlog since, would read as the relay's at the later pass and the decision would reach
// nobody; read the other way round, it would go out twice.
//
// Whether the relay carries it is read of the ask's own issue (Decision.AskIssue), the issue that
// relay reads, and never of the agent's conversation issue: a phase worker opens its findings as
// an ask on the controller's report issue (skill://legion-worker/references/findings.md), an
// issue in no tree the daemon records, and the relay sends nothing for an ask of one. So the loop
// passes such a decision on even when the agent's own tree is parked.
type routedDecisions struct {
	outbox *outbox
	now    func() time.Time
	log    *slog.Logger
}

func (d routedDecisions) Decide(ctx context.Context, decision answerloop.Decision) error {
	return d.pass(ctx, decision, func(ctx context.Context, tx pgx.Tx) (bool, error) { return d.relayCarries(ctx, tx, decision) })
}

func (d routedDecisions) Relayed(ctx context.Context, decision answerloop.Decision) (bool, error) {
	relayed := false
	if err := store.Transact(ctx, d.outbox.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		relayed, err = d.relayCarries(ctx, tx, decision)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the parked-decision relay carries the decision %s: %w", decision.ID, err)
	}
	return relayed, nil
}

func (d routedDecisions) Pass(ctx context.Context, decision answerloop.Decision) error {
	return d.pass(ctx, decision, func(context.Context, pgx.Tx) (bool, error) { return decision.Relayed, nil })
}

// pass is Decide's and Pass's one body: relayedBy answers, inside the pass's transaction, whether
// the parked-decision relay carries the decision itself.
func (d routedDecisions) pass(ctx context.Context, decision answerloop.Decision, relayedBy func(context.Context, pgx.Tx) (bool, error)) error {
	conv := decision.Conversation
	notice := record.Notice{Kind: record.AgentDecisionNotice, Role: conv.Role, AgentDecision: &record.AgentDecision{
		ID: decision.ID, Issue: conv.Issue, Session: conv.Session, Asker: decision.Asker, Ref: decision.Ref,
		Text: record.AgentDecisionText(decision.Text, decision.Ref),
	}}
	// to is whom the decision was queued for, empty when an earlier hand-off passed it on or when
	// the parked-decision relay owns it (relayed).
	to, relayed := "", false
	// The pass is its own transaction (store.Transact), which runs the commit hook the row's write
	// registers once it commits.
	if err := store.Transact(ctx, d.outbox.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := d.outbox.records.MarkProcessed(ctx, tx, decisionPassedSource, decision.ID)
		if err != nil || !fresh {
			return err
		}
		relayed, err = relayedBy(ctx, tx)
		if err != nil {
			return err
		}
		if relayed {
			return nil
		}
		architect, err := d.decisionRoute(ctx, tx, conv.Issue)
		if err != nil {
			return err
		}
		var payload record.OutboxPayload = record.ControllerNotice(notice)
		to = "the controller"
		if architect != "" {
			payload, to = notice, string(architect)
		}
		row, err := record.NewOutboxRow(conv.Issue, payload, d.now())
		if err != nil {
			return fmt.Errorf("the agent-decision notice of %s: %w", decision.ID, err)
		}
		return d.outbox.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("pass the decision %s on: %w", decision.ID, err)
	}
	switch {
	case relayed:
		d.log.Info("answers: decision left to the parked-decision relay of the tree its ask stands in", "decision", decision.ID,
			"issue", conv.Issue, "ask_issue", decision.AskIssue, "role", conv.Role, "session", conv.Session,
			"asker", decision.Asker, "ref", decision.Ref)
	case to != "":
		d.log.Info("answers: decision passed on", "decision", decision.ID, "to", to, "issue", conv.Issue, "role", conv.Role,
			"session", conv.Session, "asker", decision.Asker, "ref", decision.Ref)
	}
	return nil
}

// relayCarries says whether the parked-decision relay carries decision itself,
// judged by that relay's own rules and on the issue the ask stands on, which is the issue it
// reads: the ask's kind, which the relay's two paths gate on (relayOwns), and the tree that issue
// stands in with who decided (workflow.RelaysDecision). Everything else is this loop's to pass on
// — an ask of an issue the daemon does not record, a tree that runs, a lingering root someone
// moved back into the workflow, a decision no person made, and an answer of a kind the relay
// leaves alone — so no decision reaches nobody and none reaches the controller twice.
func (d routedDecisions) relayCarries(ctx context.Context, tx pgx.Tx, decision answerloop.Decision) (bool, error) {
	if !relayOwns(decision) || decision.AskIssue == "" {
		return false, nil
	}
	return workflow.RelaysDecision(ctx, tx, d.outbox.records, decision.AskIssue, decision.Asker, d.outbox.gatedSteps)
}

// relayOwns says whether the parked-decision relay sends a decision of this ask's kind at all:
// every reply on an ask's thread, which the relay sends whatever the ask's kind (workflow's
// dispatchAskReply), and a person's answer only of an ask kind it answers for
// (record.RelaysAskAnswer, workflow's dispatchAskClosed). An answer the relay leaves alone — a
// legacy `action` ask's, or one whose event names no kind — is this loop's to pass on wherever
// its ask stands, so no decision reaches nobody.
func relayOwns(decision answerloop.Decision) bool {
	return !decision.Answered || record.RelaysAskAnswer(decision.AskKind)
}

// decisionRoute is where a decision on the agent's issue key goes once it is this loop's to pass
// on (relayCarries), read through tx as the outbox reads a notice's route (readNoticeRoute,
// noticeArchitect): the architect that owns the issue when it holds its role (holdsItsRole) and
// its tree neither lingers nor has closed. No architect is the controller's: the tree's architect
// is suspended, being stopped, failed, retired or not supervised, its root lingers — parked, or
// on a status someone moved back into the workflow — or the issue is not recorded in a tree the
// daemon routes notices of.
func (d routedDecisions) decisionRoute(ctx context.Context, tx pgx.Tx, key string) (claim.Token, error) {
	issue, route, err := d.outbox.readNoticeRoute(ctx, tx, key, map[string]noticeRoute{})
	switch {
	case errors.Is(err, errNoticeUnroutable):
		return "", nil
	case err != nil:
		return "", err
	case route.root.Lingers():
		return "", nil
	}
	architect, err := noticeArchitect(route.project, route.issues, issue, record.Notice{Kind: record.AgentDecisionNotice}, d.outbox.holdsItsRole)
	if err != nil || !d.outbox.holdsItsRole(architect) {
		return "", nil
	}
	return architect, nil
}
