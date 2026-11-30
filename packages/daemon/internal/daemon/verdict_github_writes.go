package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// verdictWritesAt is what the store records the daemon wrote on one head: the GitHub id of each
// check run and of each commit status, the node id of each status, by which GitHub's GraphQL API
// names it (store.VerdictWrite.NodeID), and the conclusion of the newest write, the last the store
// records there, verdict.None where it records none.
type verdictWritesAt struct {
	runs, statuses map[int64]bool
	statusNodes    map[string]bool
	newest         verdict.Conclusion
}

// headWrites is one write's reading of what the store records on the head it writes
// (recordedVerdictWrites), which the head's decision and the write both ask for, read once. The zero
// value has read nothing.
type headWrites struct {
	at   verdictWritesAt
	read bool
}

// recordedVerdictWrites is what the store records the daemon wrote on target's head, read once in
// the write once is of.
func (w *workflowRuntime) recordedVerdictWrites(ctx context.Context, target verdictTarget, once *headWrites) (verdictWritesAt, error) {
	if once.read {
		return once.at, nil
	}
	at := verdictWritesAt{runs: map[int64]bool{}, statuses: map[int64]bool{}, statusNodes: map[string]bool{}, newest: verdict.None}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		writes, err := store.VerdictWritesTx(ctx, tx, target.repository, target.head)
		for _, written := range writes {
			if written.Kind == store.VerdictWriteCheckRun {
				at.runs[written.GitHubID] = true
			} else {
				at.statuses[written.GitHubID] = true
				if written.NodeID != "" {
					at.statusNodes[written.NodeID] = true
				}
			}
			at.newest = verdict.Conclusion(written.Conclusion)
		}
		return err
	})
	if err == nil {
		once.at, once.read = at, true
	}
	return at, err
}

// checkOutput is the title and summary of a check run's output, as GitHub lists them and as a write
// sends them.
type checkOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// listedCheckRun is one check run as GitHub lists a commit's (GET /commits/{ref}/check-runs): its
// id, its conclusion, its output, and the id of the App that made it, which a rename of the App
// leaves as it is.
type listedCheckRun struct {
	ID         int64       `json:"id"`
	Conclusion string      `json:"conclusion"`
	Output     checkOutput `json:"output"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// listedStatus is one commit status as GitHub lists a commit's (GET /commits/{ref}/statuses),
// newest first: its id, its node id, its context, its state and the id of the account that created
// it, which a rename of the App leaves as it is for its bot.
type listedStatus struct {
	ID      int64  `json:"id"`
	NodeID  string `json:"node_id"`
	Context string `json:"context"`
	State   string `json:"state"`
	Creator struct {
		ID int64 `json:"id"`
	} `json:"creator"`
}

// headView is what GitHub shows of legion-verdict at one head, read over REST (restHeadView) or in
// the writers' sweep's listing (sweptPullRequest.view): each check run of the implement App there,
// and the newest legion-verdict status the App's bot created there, nil for none.
type headView struct {
	runs   []shownRun
	status *shownStatus
}

// shownRun is one legion-verdict check run of the App at a head: its id, its conclusion as REST
// spells it ("" while it runs), and its output.
type shownRun struct {
	id         int64
	conclusion string
	output     checkOutput
}

// shownStatus is one legion-verdict status of the App's bot at a head: GitHub's id of it, 0 where
// only GraphQL named it; its node id, the one name GraphQL gives a status; and its state as REST
// spells it.
type shownStatus struct {
	id     int64
	nodeID string
	state  string
}

// holdsStatus is whether the store records status as one the daemon wrote, by GitHub's id or by its
// node id.
func (at verdictWritesAt) holdsStatus(status shownStatus) bool {
	return status.id != 0 && at.statuses[status.id] || status.nodeID != "" && at.statusNodes[status.nodeID]
}

// headOwes is what the daemon owes at one head (owedWrites): the conclusion each run and status of
// the App there should show, and its output; each run to update, with the id of the run when
// another writer made it (0 for the daemon's own); whether to create a run of its own; and whether
// to set a status of its own over the newest of the bot's, overStatus being that status's id when
// another writer made it (0 for the daemon's own).
type headOwes struct {
	shows      verdict.Conclusion
	output     checkOutput
	runs       []owedRun
	create     bool
	status     bool
	overStatus int64
}

// owedRun is one run of the App a head's write updates: its id, and foreign, its id where another
// writer made it, 0 where it is the daemon's own.
type owedRun struct{ id, foreign int64 }

// none is whether nothing is owed.
func (o headOwes) none() bool { return len(o.runs) == 0 && !o.create && !o.status }

// owedWrites is what the daemon owes at a head GitHub shows as view, decided being the head's
// decision and recorded what the store records the daemon wrote there. It is the one rule of what to
// write at a head: the write carries it out (writeDecided), and the writers' sweep queues a write
// where it owes anything (sweptHeadOwed). Each run and status of the App there should show the
// head's conclusion (shownConclusion), with that conclusion's output (verdictOutput):
//   - each run the record does not hold is updated to it, whatever it shows, and so becomes one the
//     record holds;
//   - each run the record holds is updated where it shows another conclusion or output, whether the
//     daemon's own write left the run so or another token of the App wrote over it;
//   - a run of the daemon's own is created only where the head has a conclusion and no run of the
//     App is there at all;
//   - the newest status of the App's bot gets a status of the daemon's own over it, with that
//     state, where the record does not hold it or it shows another state: GitHub reads the newest
//     status of each context.
func owedWrites(decided verdictDecision, view headView, recorded verdictWritesAt) headOwes {
	owes := headOwes{shows: shownConclusion(decided.conclusion)}
	owes.output = verdictOutput(decided.kind, owes.shows)
	for _, run := range view.runs {
		switch {
		case !recorded.runs[run.id]:
			owes.runs = append(owes.runs, owedRun{id: run.id, foreign: run.id})
		case run.conclusion != string(owes.shows) || run.output != owes.output:
			owes.runs = append(owes.runs, owedRun{id: run.id})
		}
	}
	owes.create = decided.conclusion != verdict.None && len(view.runs) == 0
	if status := view.status; status != nil {
		switch {
		case !recorded.holdsStatus(*status):
			owes.status, owes.overStatus = true, status.id
		case status.state != string(owes.shows):
			owes.status = true
		}
	}
	return owes
}

// shownConclusion is what legion-verdict shows at a head whose decision concludes conclusion: that
// conclusion, and failure where it has none. So a run or status of the App at a head whose verdict
// no longer stands turns to failure, and a merge group with no verdict leaves the queue at once
// rather than at its check's timeout.
func shownConclusion(conclusion verdict.Conclusion) verdict.Conclusion {
	if conclusion == verdict.None {
		return verdict.Failure
	}
	return conclusion
}

// writeDecided writes decided's conclusion as legion-verdict on target's head with the implement
// App's verdict token (appauth.Manager.VerdictToken), minted only here, so only for a repository
// verdict_repositories names, and records each write in the store (store.VerdictWrite) and in one
// legion_verdict_write line. It reads what the store records it wrote at the head and what GitHub
// shows there (restHeadView), and writes what owedWrites says is owed.
//
// A head with no conclusion is written on only when target's overForeign is set, which is the
// writers' sweep's ask to put failure over each run and status of the App there that does not show
// it; a write a fact asks for writes nothing there and makes no GitHub call. Where the token source
// mints no verdict token (token mode, or a source with none) it writes nothing and logs that once.
// So it does while it holds no App id: an id that is no number tells no run as the App's, its own
// among them, and a write would make a new run at each write; the one ERROR where the writer is
// built says why (newVerdictWriter). One goroutine makes every write (writeVerdicts), so no two
// writes of one head read its runs together and each create one. once is the write's reading of the
// store at the head (recordedVerdictWrites).
func (w *workflowRuntime) writeDecided(ctx context.Context, target verdictTarget, decided verdictDecision, once *headWrites) error {
	if decided.conclusion == verdict.None && !target.overForeign || w.verdicts.appID == 0 {
		return nil
	}
	serving := w.repositories.serving(target.repository)
	lease, minted, err := w.verdictLease(ctx, serving.Owner())
	if err != nil || !minted {
		return err
	}
	client := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(w.githubAPI, serving)}
	call, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	recorded, err := w.recordedVerdictWrites(ctx, target, once)
	if err != nil {
		return err
	}
	view, err := w.restHeadView(call, client, serving, target.head, appauth.BotUserID(lease.Identity))
	if err != nil {
		return err
	}
	owes := owedWrites(decided, view, recorded)
	for _, run := range owes.runs {
		if err := w.updateVerdictRun(call, client, target, decided.kind, run.id, owes, run.foreign); err != nil {
			return err
		}
	}
	if owes.create {
		if err := w.createVerdictRun(call, client, target, decided.kind, owes); err != nil {
			return err
		}
	}
	if owes.status {
		return w.createVerdictStatus(call, client, target, decided.kind, owes.shows, owes.overStatus)
	}
	return nil
}

// restHeadView is what GitHub's REST API shows of legion-verdict at head of repository (headView):
// the check runs the App made there, of every attempt (GET /commits/{sha}/check-runs), told by the
// App's id; and the newest legion-verdict status its bot created there (GET /commits/{sha}/statuses,
// newest first), told by bot, the bot user's id the verdict lease's identity names
// (appauth.BotUserID), the creator.id C56 reads. A rename of the App changes neither id. bot 0 tells
// no status. Where the newest legion-verdict status there is another account's, the writer keeps
// what lies beneath it (verdictWriter.see), which the writers' sweep's listing cannot show.
func (w *workflowRuntime) restHeadView(ctx context.Context, client githubrest.Client, repository ghrepo.Repository, head string, bot int64) (headView, error) {
	runs, err := githubrest.GetListPages[listedCheckRun](ctx, client, "/commits/"+head+"/check-runs?check_name="+verdict.CheckName+"&filter=all", "check_runs")
	if err != nil {
		return headView{}, fmt.Errorf("list the legion-verdict runs of %s at %s: %w", repository, head, err)
	}
	var view headView
	for _, run := range runs {
		if run.App.ID == w.verdicts.appID {
			view.runs = append(view.runs, shownRun{id: run.ID, conclusion: run.Conclusion, output: run.Output})
		}
	}
	statuses, err := githubrest.GetPages[listedStatus](ctx, client, "/commits/"+head+"/statuses")
	if err != nil {
		return headView{}, fmt.Errorf("list the commit statuses of %s at %s: %w", repository, head, err)
	}
	if bot == 0 {
		return view, nil
	}
	var newest *listedStatus
	for i, status := range statuses {
		if status.Context != verdict.CheckName {
			continue
		}
		if newest == nil {
			newest = &statuses[i]
		}
		if status.Creator.ID == bot {
			view.status = &shownStatus{id: status.ID, nodeID: status.NodeID, state: status.State}
			break
		}
	}
	if newest != nil && newest.Creator.ID != bot {
		w.verdicts.see(repository, newest.NodeID, view.status)
	}
	return view, nil
}

// verdictLease is the verdict token on owner, and whether one was minted: none where the token
// source mints no verdict token, which is logged once (verdictTokenMode), so the writer and the
// writers' sweep read nothing that could lead to no write.
func (w *workflowRuntime) verdictLease(ctx context.Context, owner string) (appauth.Lease, bool, error) {
	var lease appauth.Lease
	err := appauth.ErrNoVerdictToken
	if w.verdicts.mint != nil {
		lease, err = w.verdicts.mint.VerdictToken(ctx, owner)
	}
	if errors.Is(err, appauth.ErrNoVerdictToken) {
		w.verdicts.tokenMode.Do(func() { w.log.Warn(verdictTokenMode, "owner", owner) })
		return appauth.Lease{}, false, nil
	}
	if err != nil {
		return appauth.Lease{}, false, fmt.Errorf("mint the verdict token for %s: %w", owner, err)
	}
	return lease, true, nil
}

// verdictOutput is the output a check run of legion-verdict shows when it concludes conclusion on
// a head of kind (headLegion, headOutside).
func verdictOutput(kind string, conclusion verdict.Conclusion) checkOutput {
	return checkOutput{
		Title:   verdict.CheckName + ": " + string(conclusion),
		Summary: "The Legion daemon wrote this from the verdicts it records at this " + kind + " head.",
	}
}

// createVerdictRun creates the daemon's own legion-verdict check run on target's head, a head of
// kind, completed with the conclusion and output owes gives it (POST /check-runs), and records it.
func (w *workflowRuntime) createVerdictRun(ctx context.Context, client githubrest.Client, target verdictTarget, kind string, owes headOwes) error {
	var created struct {
		ID int64 `json:"id"`
	}
	if err := client.Post(ctx, "/check-runs", map[string]any{"name": verdict.CheckName, "head_sha": target.head, "status": "completed",
		"conclusion": string(owes.shows), "output": owes.output}, &created); err != nil {
		return fmt.Errorf("create legion-verdict on %s at %s: %w", target.repository, target.head, err)
	}
	return w.recordVerdictWrite(ctx, target, kind, store.VerdictWriteCheckRun, created.ID, "", owes.shows, 0)
}

// updateVerdictRun updates check run id on target's head, a head of kind, to the conclusion and
// output owes gives it (PATCH /check-runs/{id}), and records it, foreign being the id of the run
// when another writer made it, 0 when it is the daemon's own.
func (w *workflowRuntime) updateVerdictRun(ctx context.Context, client githubrest.Client, target verdictTarget, kind string, id int64, owes headOwes, foreign int64) error {
	if err := client.Patch(ctx, "/check-runs/"+strconv.FormatInt(id, 10), map[string]any{"status": "completed",
		"conclusion": string(owes.shows), "output": owes.output}, nil); err != nil {
		return fmt.Errorf("update legion-verdict run %d on %s at %s: %w", id, target.repository, target.head, err)
	}
	return w.recordVerdictWrite(ctx, target, kind, store.VerdictWriteCheckRun, id, "", owes.shows, foreign)
}

// createVerdictStatus sets a legion-verdict commit status of the daemon's own on target's head with
// conclusion's state (POST /statuses/{sha}) and records it with the node id GitHub answers, foreign
// being the id of the status of another writer it goes over, 0 for one of the daemon's own.
func (w *workflowRuntime) createVerdictStatus(ctx context.Context, client githubrest.Client, target verdictTarget, kind string, conclusion verdict.Conclusion, foreign int64) error {
	var created struct {
		ID     int64  `json:"id"`
		NodeID string `json:"node_id"`
	}
	if err := client.Post(ctx, "/statuses/"+target.head, map[string]any{"state": string(conclusion), "context": verdict.CheckName,
		"description": "Written by the Legion daemon from the verdicts it records at this " + kind + " head."}, &created); err != nil {
		return fmt.Errorf("set the legion-verdict status on %s at %s: %w", target.repository, target.head, err)
	}
	return w.recordVerdictWrite(ctx, target, kind, store.VerdictWriteStatus, created.ID, created.NodeID, conclusion, foreign)
}

// recordVerdictWrite logs one write GitHub made in one legion_verdict_write line, and records it
// in the store: the repository, the pull request, the head and its kind, what was written, its
// GitHub id and, for a status, its node id, the conclusion, and the id of another writer's run or
// status it went over (0 for none), which is what a read of the App's runs at a head matches each
// one against (spec R19). The line comes first, so a write the store fails to record is still
// named; the store's failure is the write's, and the next sweep writes over the run its record does
// not hold.
func (w *workflowRuntime) recordVerdictWrite(ctx context.Context, target verdictTarget, kind string, written store.VerdictWriteKind, id int64, nodeID string,
	conclusion verdict.Conclusion, foreign int64) error {
	w.log.Info("legion_verdict_write", "repository", target.repository.String(), "pull_request", target.number, "head", target.head,
		"head_kind", kind, "kind", string(written), "id", id, "conclusion", string(conclusion), "foreign_id", foreign)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordVerdictWriteTx(ctx, tx, store.VerdictWrite{Repository: target.repository, Head: target.head, Kind: written,
			GitHubID: id, NodeID: nodeID, Conclusion: store.VerdictConclusion(conclusion), ForeignID: foreign, WrittenAt: w.clockNow().UTC()})
		return err
	}); err != nil {
		return fmt.Errorf("record the write of legion-verdict %s %d on %s at %s: %w", written, id, target.repository, target.head, err)
	}
	return nil
}
