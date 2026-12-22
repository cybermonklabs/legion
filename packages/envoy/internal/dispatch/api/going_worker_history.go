package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// priorWorkerTurns projects earlier turns of the same owner and conversation.
// A saved answer inherits the authorization of its evidence, not the model's text.
// This slice can prove that inheritance for single-issue turns only. The worker
// reuses these notes only for a new answer about that same issue.
func (a *AgentListener) priorWorkerTurns(ctx context.Context, run *goingrun.Claimed, caller resolvedCaller) ([]agentwire.Turn, *agentwire.Error) {
	rows, err := a.s.deps.Store.Pool.Query(ctx, `
		select e.id::text, left(e.words, 4000),
			array(select s.note from going_run_steps s where s.run_id = e.id and s.kind = 'model'
				and s.body ? 'sourced_prose_used' order by s.step desc limit 1),
			array(select distinct (s.body->'call')::text from going_run_steps s where s.run_id = e.id and s.kind = 'tool' limit 2)
		from going_runs r
		join going_runs e on coalesce(e.conversation_id,e.id) = coalesce(r.conversation_id,r.id)
			and e.author_login = r.author_login and (e.created_at,e.id) < (r.created_at,r.id)
		where r.id = $1::uuid and e.state = 'done'
		order by e.created_at desc,e.id desc limit $2
	`, run.ID, agentwire.EarlierTurns)
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallClaim, err)
	}
	type savedTurn struct {
		agentwire.Turn
		reads []string
	}
	past, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (savedTurn, error) {
		var turn savedTurn
		err := row.Scan(&turn.Run, &turn.Words, &turn.Notes, &turn.reads)
		return turn, err
	})
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallClaim, err)
	}
	slices.Reverse(past)
	turns := make([]agentwire.Turn, 0, len(past))
	checked := make(map[string]bool)
	for _, turn := range past {
		if len(turn.reads) != 1 || len(turn.Notes) != 1 || len(turn.Notes[0]) > 503 {
			continue
		}
		tool, args, err := agentwire.ReadSavedCall(json.RawMessage(turn.reads[0]))
		if err != nil || tool != agentwire.ReadProgress {
			continue
		}
		var target struct{ Issue, Project string }
		if json.Unmarshal(args, &target) != nil || target.Project != "" || !text.IsIssueKey(target.Issue) {
			continue
		}
		if refusal := a.checkSavedRead(ctx, caller, turn.Run, tool, args, nil, checked); refusal != nil {
			if refusal.Code == agentwire.CodeCallRefused {
				continue
			}
			return nil, refusal
		}
		turn.Issue = target.Issue
		turns = append(turns, turn.Turn)
	}
	return turns, nil
}

// verifyWorkerEvidence rechecks the current lease, grant and saved sources
// before a prose attempt or publication of a sourced reply or block.
func (a *AgentListener) verifyWorkerEvidence(ctx context.Context, run, token string) *agentwire.Error {
	request := agentwire.CallRequest{Run: run, LeaseToken: token}
	caller, refusal := a.authorizeCall(ctx, request)
	if refusal != nil {
		return refusal
	}
	rows, err := a.s.deps.Store.Pool.Query(ctx, `
		select step, body->'call', case when body#>>'{call,tool}' = $2 then body end
		from going_run_steps where run_id = $1::uuid and kind = 'tool' order by step limit 129
	`, run, agentwire.ReadRoster)
	if err != nil {
		return goingAgentFailed(agentwire.CallFrames, err)
	}
	type source struct {
		step         int
		call, roster json.RawMessage
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var s source
		err := row.Scan(&s.step, &s.call, &s.roster)
		return s, err
	})
	if err != nil {
		return goingAgentFailed(agentwire.CallFrames, err)
	}
	if len(sources) > 128 {
		return goingAgentRefusal(agentwire.CodeCallRefused, "too many saved evidence sources")
	}
	checked := make(map[string]bool)
	for _, source := range sources {
		tool, args, err := agentwire.ReadSavedCall(source.call)
		if err != nil {
			return goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no readable source")
		}
		if goingWriteTool(tool) {
			// An approved write is evidence only where the server recorded
			// its outcome for this run and step. Never replay it as a read.
			saved, err := a.savedGoingWrite(ctx, run, source.step)
			if err != nil {
				return goingAgentFailed(agentwire.CallFrames, err)
			}
			if !saved {
				return goingAgentRefusal(agentwire.CodeCallRefused, "saved write evidence has no committed row")
			}
			continue
		}
		var roster []byte
		if tool == agentwire.ReadRoster {
			saved, err := agentwire.ReadSavedResult(source.roster)
			if err == nil && len(saved.Body) == 0 && !saved.Shortened && !saved.Counted {
				continue
			}
			if err != nil || saved.Cut || saved.Shortened {
				return goingAgentRefusal(agentwire.CodeCallRefused, "saved roster evidence is incomplete or unreadable")
			}
			roster = saved.Body
		}
		if refusal := a.checkSavedRead(ctx, caller, run, tool, args, roster, checked); refusal != nil {
			return refusal
		}
	}
	_, refusal = a.authorizeCall(ctx, request)
	return refusal
}
