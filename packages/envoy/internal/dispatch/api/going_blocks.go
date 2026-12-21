package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// blockCall draws the block a run's model asked for (agentwire.KindBlock) from the run's saved
// tool results and from nothing else: the server parses the spec, which holds no number of the
// model's (going.ParseRunBlock), reads the saved tool steps it names, each with the whole answer
// its call was given where the step keeps it in its column whole, though the model was given only
// its first bytes (goingRunResults), and runs its chain over their rows (going.RunBlock.Draw). It
// answers the block it drew, which the agent shows as the step's block frame, so every number the
// block shows is the server's. A spec it refuses, steps whose whole answers pass what one block
// reads, or results that are not whole or hold no rows - a result the server cut, which names a
// narrower read of its tool, which answers fewer rows, a step that keeps only the first bytes the
// model was given, a list whose last page no named step read - are refused BLOCK_REFUSED with
// what to read or write instead.
func (a *AgentListener) blockCall(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	block, err := going.ParseRunBlock(request.Block)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBlockRefused, "%v", err)
	}
	results, refusal := a.s.goingRunResults(ctx, request.Run, block.StepNumbers())
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	checked := make(map[string]bool)
	for _, result := range results {
		if result.Unread != "" || result.NotWhole != "" || result.Status/100 != 2 {
			continue // Draw refuses the incomplete evidence.
		}
		if refusal := a.checkSavedRead(ctx, caller, request.Run, result.Tool, result.Arguments, result.Body, checked); refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
	}
	drawn, err := block.Draw(results)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBlockRefused, "%v", err)
	}
	body, err := json.Marshal(drawn)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentFailed(agentwire.CallCall, err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

// goingRunResults transfers bodies and whole answers only when their combined
// size meets the input limit. Oversize rows never reach the Go process.
func (s *server) goingRunResults(ctx context.Context, run string, steps []int) ([]going.Result, *agentwire.Error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with sized as materialized (
			select coalesce(sum(octet_length(body::text)::bigint + coalesce(octet_length(whole), 0)), 0) as saved_bytes
			from going_run_steps where run_id = $1::uuid and kind = $2 and step = any($3::int[])
		)
		select saved_bytes, s.step, s.body, s.whole
		from sized left join going_run_steps s on saved_bytes <= $4
		  and s.run_id = $1::uuid and s.kind = $2 and s.step = any($3::int[])
		order by s.step
	`, run, agentwire.StepTool, steps, agentwire.CallBodyLimit)
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallCall, fmt.Errorf("read the saved tool steps of run %s: %w", run, err))
	}
	var size int64
	results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (going.Result, error) {
		var step *int
		var body, whole []byte
		if err := row.Scan(&size, &step, &body, &whole); err != nil {
			return going.Result{}, err
		}
		if step == nil {
			return going.Result{}, nil
		}
		saved, err := agentwire.ReadWholeResult(body, whole)
		if err != nil {
			return going.Result{Step: *step, Call: 1, Unread: err.Error()}, nil
		}
		result := going.Result{Step: *step, Call: saved.Call, Tool: saved.Tool, Arguments: saved.Arguments, Status: saved.Status, Body: saved.Body}
		switch {
		case saved.Cut:
			result.NotWhole = fmt.Sprintf("was cut by the server at %d bytes, and what it held past them is not saved; a narrower read, which answers fewer rows, is %s",
				agentwire.CallBodyLimit, narrowerGoingRead(saved.Tool))
		case saved.Shortened:
			result.NotWhole = "holds only the first bytes of it you were given, which is all the step saved"
		}
		return result, nil
	})
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallCall, err)
	}
	if size > agentwire.CallBodyLimit {
		return nil, goingAgentRefusal(agentwire.CodeBlockRefused,
			"saved step bodies and whole answers use %d bytes; one block can read %d bytes. Ask for a block over fewer steps.",
			size, agentwire.CallBodyLimit)
	}
	if len(results) == 1 && results[0].Step == 0 {
		return nil, nil
	}
	return results, nil
}

func narrowerGoingRead(tool string) string {
	for _, spec := range toolspec.DispatchTools {
		if spec.Name != tool {
			continue
		}
		fields := make([]string, len(spec.Arguments))
		for i, field := range spec.Arguments {
			fields[i] = field.Name
		}
		return agentwire.NarrowerRead(tool, fields)
	}
	return agentwire.NarrowerRead(tool, nil)
}
