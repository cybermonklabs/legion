package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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

func (a *AgentListener) carryPriorWorkerSources(ctx context.Context, tx pgx.Tx, caller resolvedCaller, run string, turns []agentwire.Turn) ([]agentwire.Turn, error) {
	kept := turns[:0]
	for _, turn := range turns {
		if err := checkReleasedWorkerSources(ctx, tx, caller, turn.Run, turn.Issue, false); err != nil {
			var denied *agentwire.Error
			if errors.As(err, &denied) && denied.Code == agentwire.CodeCallRefused {
				continue
			}
			return nil, err
		}
		rows, err := tx.Query(ctx, `select tool, array_agg(path order by path) from going_run_sources
			where run_id = $1::uuid group by tool order by tool`, turn.Run)
		if err != nil {
			return nil, err
		}
		type sourcePaths struct {
			tool  string
			paths []string
		}
		sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sourcePaths, error) {
			var source sourcePaths
			err := row.Scan(&source.tool, &source.paths)
			return source, err
		})
		if err != nil {
			return nil, err
		}
		sources = append(sources, sourcePaths{tool: agentwire.ReadProgress, paths: []string{"/api/v2/issues/" + turn.Issue}})
		for _, source := range sources {
			if err := recordGoingSources(ctx, tx, run, source.tool, source.paths, nil); err != nil {
				return nil, err
			}
		}
		kept = append(kept, turn)
	}
	return kept, nil
}

func (a *AgentListener) verifyWorkerEvidence(ctx context.Context, run, token string) *agentwire.Error {
	caller, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: run, LeaseToken: token})
	if refusal != nil {
		return refusal
	}
	if refusal := a.verifySavedWorkerEvidence(ctx, a.s.deps.Store.Pool, caller, run); refusal != nil {
		return refusal
	}
	_, refusal = a.authorizeCall(ctx, agentwire.CallRequest{Run: run, LeaseToken: token})
	return refusal
}

func (a *AgentListener) verifySavedWorkerEvidence(ctx context.Context, q queryer, caller resolvedCaller, run string) *agentwire.Error {
	rows, err := q.Query(ctx, `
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
			saved, err := savedGoingWrite(ctx, q, run, source.step)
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
	return nil
}
