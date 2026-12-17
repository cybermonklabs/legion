package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// engineWorkspaceDir is the issue workspace the runtime cfg names tells every role process of an
// issue as LEGION_WORKSPACE, and the directory every role process but the reviewer's starts in,
// which every task the engine composes names (workflow.Config.WorkspaceDir) and every send of a
// worker's task names again (workingCopy): each runtime's own function that places the workspace,
// sandbox.WorkspaceDir under Kubernetes and tmux.WorkspaceDir under the state directory under
// tmux. It is asked for the issue key and the repository it is handed: at a composing the
// repository the issue's record holds (workflow.WorkingCopy), and at a send the one the claim's
// process works (supervise.Claim.WorkingRepository), the zero Repository for a launch that named
// none. A task on a branch of its own asks it for the name of its working copy, <KEY>.<part>, in
// place of the key, and gets that name's directory beside the issue's workspace, in the same
// directory of workspaces (workspace.Location). A record that holds no repository, or one that
// does not parse, is not asked of the runtime: no launch of it reaches the runtime
// (specs.workerSpawnSpec refuses it), so its task names the branch alone. The runtime answers the
// zero Repository as its launch does: tmux places such a pane in `<state_dir>/workspaces/<issue>`,
// and the Sandbox runtime refuses it (workspace.Location). A repository the runtime refuses names
// no directory, and the task names the branch alone.
func engineWorkspaceDir(cfg config.Config) workflow.WorkspaceDir {
	place := func(repo ghrepo.Repository, issue string) (string, error) {
		return tmux.WorkspaceDir(cfg.StateDir, repo, issue)
	}
	if cfg.Runtime.Name == "kubernetes" {
		place = sandbox.WorkspaceDir
	}
	return func(key string, repo ghrepo.Repository) string {
		dir, err := place(repo, key)
		if err != nil {
			return ""
		}
		return dir
	}
}

// workingCopy answers supervise's Deps.WorkingCopy: a worker's held task, a phase's or a retro's of
// no phase, after the close or beside the merge (workflow's retroTask opens with the same line),
// with its working copy line written again at the moment it is about to be sent, from the
// repository the process it goes to works (supervise.Claim.WorkingRepository), which the launch
// that started that process recorded: the repository its pod was built from, or that of its spec
// where its place names none.
// The engine composed the line from the issue's record when the start was written, and the task
// is kept as composed (record.PhaseRow.EntryTask, the claim's pending delivery, an outbox row
// waiting for its lane) until a send. A correction of the issue's repository
// (record.Store.CorrectIssueRepository) moves that record at once, before or after the composing,
// and the process only at its next launch: a tmux pane goes on in the workspace of the repository
// the issue left until it is launched again, and nothing makes the new repository's workspace
// before that launch; a pod goes on in its clone until its update round replaces it. So the line
// names the workspace the agent that reads it is in, and a relaunch moves it. The agent is told
// the work moved by the correction sentences in the addressing of each launch after the
// correction (addressingFragment), not by this line: a process launched before the correction
// gets neither until its next launch. The line is the engine's, written under the directory the
// runtime gives that repository (workflow.Engine.WorkingCopyAtSend, engineWorkspaceDir), and for a
// launch that named none under the directory it gives the zero Repository: a tmux pane's
// `<state_dir>/workspaces/<issue>`, and none under Kubernetes, whose line names the branch alone.
//
// A task that carries news of the approved design (supervise.Delivery.News) holds the start's own
// text twice: in its text and in the news, which every send renders the text from again
// (designNews, record.DeliveryNews.Task). Both are written again, so the next render says what
// this send does. Where the line already names that workspace, the bytes the delivery carries
// are answered unchanged.
//
// A claim that records no working repository keeps the task as it is: one that records no
// process, and one whose process an earlier release launched, which recorded none, so the line
// stays as the task was composed until this release launches that claim. A held news the answer
// cannot decode returns its error: the machine sends nothing then, and a later trigger that asks
// of the same held news gets the same error, since nothing here reads a record that could change.
func (w *workflowRuntime) workingCopy(_ context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	if c.WorkingRepository == nil {
		return d.Task, d.News, nil
	}
	task := w.engine.WorkingCopyAtSend(d.Task, c.Issue, *c.WorkingRepository)
	if len(d.News) == 0 {
		return task, d.News, nil
	}
	carried, err := heldNews(c, d.News)
	if err != nil {
		return "", nil, err
	}
	own := w.engine.WorkingCopyAtSend(carried.Task, c.Issue, *c.WorkingRepository)
	if own == carried.Task {
		return task, d.News, nil
	}
	carried.Task = own
	news, err := json.Marshal(carried)
	if err != nil {
		return "", nil, fmt.Errorf("encode the news the task held for %s carries: %w", c.Token, err)
	}
	return task, news, nil
}

// identityAs is the bot of app, the App role acts as, from the lease the token source mints for
// the owner whose installation holds the repository the role works (the identity is fetched once
// per App and cached).
//
// recorded is the repository the issue's record names, and the mint is made for the owner GitHub
// serves it under now (repositories.serving): the record keeps the name it was written under
// until the one-time rename pass writes the pair's `to` over it (renamePass), while after a
// transfer the installation that covers the repository is the owner it moved to's. Taking the
// repository rather than an owner keeps that rule here, in the place a launch's spec reaches
// (specs.SpawnSpec), so no launch of a tree open at the transfer mints on an owner the repository
// has left and fails.
func (w *workflowRuntime) identityAs(ctx context.Context, app appauth.AppRole, role claim.Role, recorded ghrepo.Repository) (runtime.GitIdentity, error) {
	served := w.repositories.serving(recorded)
	lease, err := w.tokens.Token(ctx, app, served.Owner(), []string{served.Name()})
	if err != nil {
		return runtime.GitIdentity{}, fmt.Errorf("mint the %s App lease for %s on %s: %w", app, role, served, err)
	}
	return lease.Identity, nil
}

// knownIdentity is the bot identity app commits as where the token source already holds it
// (appauth.KnownIdentities: the identity a lease of that App fetched), read with no mint and no
// call to GitHub; false before that App's first lease, and for a token source that answers no
// such read, a test's fake among them. A bot identity is the App's own and no owner's, so it
// needs no repository. A launch's table of every role's identity reads it for the other App than
// the one the claim's role acts as on its issue (specs.knownIdentity), so it costs that App no
// mint while the daemon knows its identity. The caller names the App, since the App of a role of
// an issue's plan is that issue's (appauth.RoleApps.Of).
func (w *workflowRuntime) knownIdentity(app appauth.AppRole) (runtime.GitIdentity, bool) {
	known, ok := w.tokens.(appauth.KnownIdentities)
	if !ok {
		return runtime.GitIdentity{}, false
	}
	return known.KnownIdentity(app)
}

// ensureWorkspace provisions an issue's workspace on the daemon's host when a launch finds it
// missing, not checked out, or still carrying a checkout marker (outbox.ensureWorkspace), through
// the outbox, which orders every provision of the shared clones (provisionLocks). The outbox exists
// from attach on, and attach runs before supervision restores or launches any claim.
func (w *workflowRuntime) ensureWorkspace(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
	if w.outbox == nil {
		return fmt.Errorf("provision the workspace of %s: the workflow's outbox is not attached yet", issue)
	}
	return w.outbox.ensureWorkspace(ctx, issue, repo, defaultBranch)
}

// ensureReviewObjects fills an issue workspace's shared object store with a tmux review role's
// launch's two commits through the outbox (outbox.ensureReviewObjects), which orders it with every
// other provision of the shared clone, as ensureWorkspace does.
func (w *workflowRuntime) ensureReviewObjects(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error {
	if w.outbox == nil {
		return fmt.Errorf("prepare review of %s: the workflow's outbox is not attached", issue)
	}
	return w.outbox.ensureReviewObjects(ctx, issue, repo, git, base, head)
}

// workspaceHeldBy is whether an issue holds its workspace under rt: its Sandbox, where rt keeps
// one per issue (issuePods, the Kubernetes runtime's), and otherwise the workspace directory a
// daemon on its own host provisions for the issue and repo under stateDir (workspace.Location).
//
// Its one reader, keptRepository, asks it of an issue the workflow does not record. IssueSandbox
// answers a Sandbox its store holds absent only where a release kept it with the issue's volume
// (ReleaseIssue) or where it is going: being deleted, or taken by the runtime's own delete. The
// store authorizes neither the release nor the close of an issue it holds no row of
// (store.IssueRelease, store.IssueSuspension). So such an issue's Sandbox answers present for as
// long as it lives, until a delete takes it with the workspace on it.
func workspaceHeldBy(rt runtime.Runtime, stateDir string) func(issue string, repo ghrepo.Repository) bool {
	if pods, ok := rt.(issuePods); ok {
		return func(issue string, _ ghrepo.Repository) bool {
			_, present := pods.IssueSandbox(issue)
			return present
		}
	}
	return func(issue string, repo ghrepo.Repository) bool {
		_, err := workspaceDir(stateDir, repo, issue)
		return err == nil
	}
}

// workspaceDir is the workspace directory a daemon on its own host provisions for issue and repo
// under stateDir (workspace.Location), "" where Location names none, and what os.Stat answers for
// it, Location's refusal where it names none. Each caller keeps its own rule for what that means:
// a held workspace (workspaceHeldBy) and a rename the pass keeps an issue from (workspaceKeep).
func workspaceDir(stateDir string, repo ghrepo.Repository, issue string) (string, error) {
	location, err := workspace.Location(stateDir, repo, issue)
	if err != nil {
		return "", err
	}
	_, err = os.Stat(location.Dir)
	return location.Dir, err
}

<<<<<<< ours
// startAtRefused tells the owning architect that the shim refused to start a next change's working
// copy at its branch (supervise's Deps.StartAtRefused), in one `next-change-workspace` notice with
// the shim's words: a person or the architect resolves the branch by the refusal's ways out, and
// the task waits for that, charged nothing. It answers nil only once the notice's row has
// committed, in its own transaction under ctx, the machine's claim-write deadline, since the
// machine marks the task told on that answer alone. An error is the notice's enqueue failing, and
// the task's next refusal tells again.
//
// Each task is told once (startAtRefusedSource): the notice's transaction marks the claim and the
// task (startAtRefusedKey), and a mark that stands already enqueues nothing and answers nil. The
// machine's own mark (supervise's StartAt.Told) reaches the store only with the delivery's next
// write, so a machine rebuilt over a row that never held it, after the store refused that write for
// good, or a daemon that stopped between the notice's commit and that write, asks for the telling
// again.
func (w *workflowRuntime) startAtRefused(ctx context.Context, c supervise.Claim, d supervise.Delivery, reason string) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	row, err := record.NewOutboxRow(c.Issue, startAtRefusedNotice(c, d, reason), time.Now().UTC())
	if err != nil {
		return err
	}
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.records.MarkProcessed(ctx, tx, startAtRefusedSource, startAtRefusedKey(c, d))
		if err != nil || !fresh {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("queue the notice that %s's working copy did not start at its branch: %w", c.Token, err)
	}
	return nil
}

// startAtRefusedSource is the processed-events source of a task whose refused start the owning
// architect was told of (startAtRefused), keyed by startAtRefusedKey.
const startAtRefusedSource = "start-at-refused"

// startAtRefusedKey names d, a task of claim c whose start the shim refused, for startAtRefusedSource:
// the claim's token, the task's generation and phase entry, and the branch it starts at, which
// every rewrite of the task keeps (supervise's rewritePending).
func startAtRefusedKey(c supervise.Claim, d supervise.Delivery) string {
	return fmt.Sprintf("%s:%d:%d:%s", c.Token, d.Generation, d.Entry, d.StartAt.Bookmark)
}

// startAtRefusedNotice is the owning architect's notice of a start the shim refused: which role's
// task waits, at which branch, and the shim's words as the daemon keeps a far side's text.
func startAtRefusedNotice(c supervise.Claim, d supervise.Delivery, reason string) record.Notice {
	return record.Notice{Kind: "next-change-workspace", Role: c.Role, Phase: d.Phase,
		Reason: fmt.Sprintf("The %s's task of the next change of %s, written before the change's working copy was started at %s, waits. Its shim did not start the working copy there. The shim answered: %s",
			c.Role, c.Issue, d.StartAt.Bookmark, storetext.FarSideError(reason))}
}

// branchStarted reads whether the issue's mark that a start of its working copy at its branch
// ran stands at d's generation (supervise's Deps.BranchStarted, record.Issue.BranchStartedGeneration):
// the send of a task of a next change written before the generation's start at the branch ran
// reads it before its start and starts nothing where it stands, since another task of the
// generation started the working copy and a worker may have worked in it since. It reads in its
// own transaction under ctx, the machine's claim-write bound.
||||||| base
// startAtRefused tells the owning architect that the shim refused to start a next change's working
// copy at its branch (supervise's Deps.StartAtRefused), in one `next-change-workspace` notice with
// the shim's words: a person or the architect resolves the branch by the refusal's ways out, and
// the task waits for that, charged nothing. It answers nil only once the notice's row has
// committed, in its own transaction under ctx, the machine's claim-write deadline, since the
// machine marks the task told on that answer alone. An error is the notice's enqueue failing, and
// the task's next refusal tells again.
//
// Each task is told once (startAtRefusedSource): the notice's transaction marks the claim and the
// task (startAtRefusedKey), and a mark that stands already enqueues nothing and answers nil. The
// machine's own mark (supervise's StartAt.Told) reaches the store only with the delivery's next
// write, so a machine rebuilt over a row that never held it, after the store refused that write for
// good, or a daemon that stopped between the notice's commit and that write, asks for the telling
// again.
func (w *workflowRuntime) startAtRefused(ctx context.Context, c supervise.Claim, d supervise.Delivery, reason string) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	row, err := record.NewOutboxRow(c.Issue, startAtRefusedNotice(c, d, reason), time.Now().UTC())
	if err != nil {
		return err
	}
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.records.MarkProcessed(ctx, tx, startAtRefusedSource, startAtRefusedKey(c, d))
		if err != nil || !fresh {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("queue the notice that %s's working copy did not start at its branch: %w", c.Token, err)
	}
	return nil
}

// startAtRefusedSource is the processed-events source of a task whose refused start the owning
// architect was told of (startAtRefused), keyed by startAtRefusedKey.
const startAtRefusedSource = "start-at-refused"

// startAtRefusedKey names d, a task of claim c whose start the shim refused, for startAtRefusedSource:
// the claim's token, the task's generation and phase entry, and the branch it starts at. Its
// delivery id is not part of it: the id can change while the task stays the same (supervise's
// rotateTaskID), and every rewrite of the task keeps these four (rewritePending).
func startAtRefusedKey(c supervise.Claim, d supervise.Delivery) string {
	return fmt.Sprintf("%s:%d:%d:%s", c.Token, d.Generation, d.Entry, d.StartAt.Bookmark)
}

// startAtRefusedNotice is the owning architect's notice of a start the shim refused: which role's
// task waits, at which branch, and the shim's words as the daemon keeps a far side's text.
func startAtRefusedNotice(c supervise.Claim, d supervise.Delivery, reason string) record.Notice {
	return record.Notice{Kind: "next-change-workspace", Role: c.Role, Phase: d.Phase,
		Reason: fmt.Sprintf("The %s's task of the next change of %s, written before the change's working copy was started at %s, waits. Its shim did not start the working copy there. The shim answered: %s",
			c.Role, c.Issue, d.StartAt.Bookmark, storetext.FarSideError(reason))}
}

// branchStarted reads whether the issue's mark that a start of its working copy at its branch
// ran stands at d's generation (supervise's Deps.BranchStarted, record.Issue.BranchStartedGeneration):
// the send of a task of a next change written before the generation's start at the branch ran
// reads it before its start and starts nothing where it stands, since another task of the
// generation started the working copy and a worker may have worked in it since. It reads in its
// own transaction under ctx, the machine's claim-write bound.
=======
// branchStarted reads whether the issue's mark that a turn began of a task of its generation whose
// acknowledged prompt carried the start of the working copy at its branch stands at d's generation
// (supervise's Deps.BranchStarted, record.Issue.BranchStartedGeneration): the send of a task of a
// next change written before that turn reads it, and carries no start where it stands, since
// another role read the start and may have worked in the working copy since. It reads in its own
// transaction under ctx, the machine's claim-write bound.
>>>>>>> theirs
// A claim of the controller, which works no checkout, and one of no issue read no mark and answer
// false; so does an issue with no record.
func (w *workflowRuntime) branchStarted(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return false, nil
	}
	var started bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		started = err == nil && issue != nil && issue.BranchStartedGeneration >= d.Generation
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether %s's working copy started at its branch in generation %d: %w", c.Issue, d.Generation, err)
	}
	return started, nil
}

// markBranchStarted raises the issue's mark to d's generation once a turn of a task of a next
// change, written before the generation's start at the branch was sent, began, an acknowledged
// prompt of the task having carried that start to its role (supervise's Deps.MarkBranchStarted,
// record.Store.MarkBranchStarted). It answers nil only
// once the mark has committed, in its own transaction under ctx, the machine's claim-write bound.
// The store's statement only raises the mark, so a second task of the generation that raced the
// first to it, and a late one of an earlier generation, change nothing. A claim of the controller and
// one of no issue write no mark.
func (w *workflowRuntime) markBranchStarted(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.MarkBranchStarted(ctx, tx, c.Issue, d.Generation)
	}); err != nil {
		return fmt.Errorf("mark that %s's working copy started at its branch in generation %d: %w", c.Issue, d.Generation, err)
	}
	return nil
}
