package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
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
			at.newest = written.Conclusion
		}
		return err
	})
	if err == nil {
		once.at, once.read = at, true
	}
	return at, err
}

// listedCheckRun is one check run as GitHub lists a commit's (GET /commits/{ref}/check-runs): its
// id, its conclusion, the title and summary of its output, and the id of the App that made it,
// which a rename of the App leaves as it is.
type listedCheckRun struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
	Output     struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
	App struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// listedStatus is one commit status as GitHub lists a commit's (GET /commits/{ref}/statuses),
// newest first: its id, context, state and the id of the account that created it, which a rename
// of the App leaves as it is for its bot.
type listedStatus struct {
	ID      int64  `json:"id"`
	Context string `json:"context"`
	State   string `json:"state"`
	Creator struct {
		ID int64 `json:"id"`
	} `json:"creator"`
}

// writeDecided writes decided's conclusion as legion-verdict on target's head with the implement
// App's verdict token (appauth.Manager.VerdictToken), minted only here, so only for a repository
// verdict_repositories names, and records each write in the store (store.VerdictWrite) and in one
// legion_verdict_write line. It reads the head's legion-verdict check runs and commit statuses
// first. It tells the App's runs by the App's id, and its bot's statuses by the bot user's id the
// verdict lease's identity names (appauth.BotUserID), the creator.id C56 reads: a rename of the App
// changes neither. What each run and status of the App there should show is the head's conclusion,
// or failure where the head has none (spec R19):
//   - each run of the App the record does not hold is updated to it, whatever it shows, and so
//     becomes one the record holds;
//   - each run the record holds is updated to it where GitHub shows it at another conclusion, or
//     with another title or summary than the head's decision gives it (verdictOutput), whether the
//     daemon's own write left the run so or another token of the App wrote over it;
//   - a run of the daemon's own is created only where the head has a conclusion and no run of the
//     App is there at all;
//   - the newest legion-verdict status the App's bot created gets a status of the daemon's own over
//     it, with that state, when the record does not hold it or GitHub shows it at another state:
//     GitHub reads the newest status of each context.
//
// A head with no conclusion is written on only when overForeign is set, which is the writers'
// sweep's ask to put failure over each run and status of the App there that does not show it; a
// write a fact asks for writes nothing there and makes no GitHub call. Where the token source mints
// no verdict token (token mode, or a source with none) it writes nothing and logs that once. So it
// does while it holds no App id: an id that is no number tells no run as the App's, its own among
// them, and a write would make a new run at each write; the one ERROR where the writer is built says
// why (newVerdictWriter). One goroutine makes every write (writeVerdicts), so no two writes of one
// head read its runs together and each create one. once is the write's reading of the store at the
// head (recordedVerdictWrites).
func (w *workflowRuntime) writeDecided(ctx context.Context, target verdictTarget, decided verdictDecision, overForeign bool, once *headWrites) error {
	if decided.conclusion == verdict.None && !overForeign || w.verdicts.appID == 0 {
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
	runs, err := githubrest.GetListPages[listedCheckRun](call, client, "/commits/"+target.head+"/check-runs?check_name="+verdict.CheckName+"&filter=all", "check_runs")
	if err != nil {
		return fmt.Errorf("list the legion-verdict runs of %s at %s: %w", serving, target.head, err)
	}
	over := decided.conclusion
	if over == verdict.None {
		over = verdict.Failure
	}
	output := verdictOutput(decided.kind, over)
	shown := false
	for _, run := range runs {
		if run.App.ID != w.verdicts.appID {
			continue
		}
		shown = true
		foreign := run.ID
		if recorded.runs[run.ID] {
			if run.Conclusion == string(over) && run.Output.Title == output["title"] && run.Output.Summary == output["summary"] {
				continue
			}
			foreign = 0
		}
		if err := w.updateVerdictRun(call, client, target, decided.kind, run.ID, over, foreign); err != nil {
			return err
		}
	}
	if decided.conclusion != verdict.None && !shown {
		if err := w.createVerdictRun(call, client, target, decided); err != nil {
			return err
		}
	}
	statuses, err := githubrest.GetPages[listedStatus](call, client, "/commits/"+target.head+"/statuses")
	if err != nil {
		return fmt.Errorf("list the commit statuses of %s at %s: %w", serving, target.head, err)
	}
	bot := appauth.BotUserID(lease.Identity)
	for _, status := range statuses {
		if status.Context != verdict.CheckName || bot == 0 || status.Creator.ID != bot {
			continue
		}
		switch {
		case !recorded.statuses[status.ID]:
			return w.createVerdictStatus(call, client, target, decided.kind, over, status.ID)
		case status.State != string(over):
			return w.createVerdictStatus(call, client, target, decided.kind, over, 0)
		}
		return nil
	}
	return nil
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

// verdictOutput is the title and summary a check run of legion-verdict shows when it concludes
// conclusion on a head of kind (headLegion, headOutside).
func verdictOutput(kind string, conclusion verdict.Conclusion) map[string]string {
	return map[string]string{
		"title":   verdict.CheckName + ": " + string(conclusion),
		"summary": "The Legion daemon wrote this from the verdicts it records at this " + kind + " head.",
	}
}

// createVerdictRun creates the daemon's own legion-verdict check run on target's head, completed
// with decided's conclusion (POST /check-runs), and records it.
func (w *workflowRuntime) createVerdictRun(ctx context.Context, client githubrest.Client, target verdictTarget, decided verdictDecision) error {
	var created struct {
		ID int64 `json:"id"`
	}
	if err := client.Post(ctx, "/check-runs", map[string]any{"name": verdict.CheckName, "head_sha": target.head, "status": "completed",
		"conclusion": string(decided.conclusion), "output": verdictOutput(decided.kind, decided.conclusion)}, &created); err != nil {
		return fmt.Errorf("create legion-verdict on %s at %s: %w", target.repository, target.head, err)
	}
	return w.recordVerdictWrite(ctx, target, decided.kind, store.VerdictWriteCheckRun, created.ID, "", decided.conclusion, 0)
}

// updateVerdictRun updates check run id on target's head to conclusion (PATCH /check-runs/{id}),
// with the output of a head of kind (verdictOutput), and records it, foreign being the id of the run
// when another writer made it, 0 when it is the daemon's own.
func (w *workflowRuntime) updateVerdictRun(ctx context.Context, client githubrest.Client, target verdictTarget, kind string, id int64, conclusion verdict.Conclusion, foreign int64) error {
	if err := client.Patch(ctx, "/check-runs/"+strconv.FormatInt(id, 10), map[string]any{"status": "completed",
		"conclusion": string(conclusion), "output": verdictOutput(kind, conclusion)}, nil); err != nil {
		return fmt.Errorf("update legion-verdict run %d on %s at %s: %w", id, target.repository, target.head, err)
	}
	return w.recordVerdictWrite(ctx, target, kind, store.VerdictWriteCheckRun, id, "", conclusion, foreign)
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
			GitHubID: id, NodeID: nodeID, Conclusion: conclusion, ForeignID: foreign, WrittenAt: w.clockNow().UTC()})
		return err
	}); err != nil {
		return fmt.Errorf("record the write of legion-verdict %s %d on %s at %s: %w", written, id, target.repository, target.head, err)
	}
	return nil
}
