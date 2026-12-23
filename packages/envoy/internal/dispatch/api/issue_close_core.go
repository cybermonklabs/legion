package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueCloseCoreFact struct {
	requestID string
	reason    string
	basis     *engineCloseBasis
	issue     engineIssue
}

type issueCloseCoreAttempt struct {
	tx     pgx.Tx
	before model.Issue
	fact   issueCloseCoreFact
	commit *issueCloseCoreCommit
}

type issueCloseCoreSweep struct {
	key       string
	actor     model.Actor
	withdrawn []model.Ask
}

type issueCloseCoreCommit struct {
	ledgers []*docs.Ledger
	sweeps  []issueCloseCoreSweep
}

func (c *issueCloseCoreCommit) Commit(ctx context.Context, tx pgx.Tx) error {
	return docs.CommitFlushed(ctx, tx, c.ledgers...)
}

func (c *issueCloseCoreCommit) Discard() {
	for _, ledger := range c.ledgers {
		ledger.Discard()
	}
	c.ledgers = nil
	c.sweeps = nil
}

func (c *issueCloseCoreCommit) Sweep(ctx context.Context, s *server) {
	for _, sweep := range c.sweeps {
		s.sweepClosedIssueAsks(ctx, sweep.key, sweep.withdrawn, sweep.actor)
	}
}

// applyEngineIssueClose takes an authorized close under the target and parent locks.
// It leaves both the receipt and the commit to the request.
func (s *server) applyEngineIssueClose(ctx context.Context, tx pgx.Tx, commit *issueCloseCoreCommit, before model.Issue, actor model.Actor, fact issueCloseCoreFact) (int64, []model.Event, error) {
	call := issueWriteCall{
		key: before.Key,
		writer: issueWriter{
			actor: actor.Recorded(), credential: actor.Credential, caller: actor,
			callerProject: projectOfWorkActor(actor),
		},
		fields: updateIssueInput{Status: new("done")},
		heldClose: &issueCloseCoreAttempt{
			tx: tx, before: before, fact: fact, commit: commit,
		},
	}
	result, err := s.writeIssueAttempt(ctx, call, nil)
	if err != nil {
		return 0, nil, err
	}
	for _, event := range result.appended {
		if event.Type == engineevent.EngineEventIssueStatusChanged {
			commit.sweeps = append(commit.sweeps, issueCloseCoreSweep{key: before.Key, actor: call.writer.actor, withdrawn: result.withdrawn})
			return int64(event.Seq), appendedEvents(result.appended...), nil
		}
	}
	return 0, nil, fmt.Errorf("close %s did not append its status fact", before.Key)
}
