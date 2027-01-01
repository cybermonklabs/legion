package going

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

func (a *AgentListener) blockCall(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	block, err := going.ParseRunBlock(request.Block)
	if err != nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBlockRefused, "%v", err)
	}
	results, refusal := Of(a.S).goingRunResults(ctx, request.Run, block.StepNumbers())
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	checked := make(map[string]bool)
	for _, result := range results {
		if result.Unread != "" || result.NotWhole != "" || result.Status/100 != 2 {
			continue
		}
		if refusal := a.checkSavedRead(ctx, caller, request.Run, result.Tool, result.Arguments, result.Body, checked); refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
	}
	drawn, err := block.Draw(results)
	if err != nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBlockRefused, "%v", err)
	}
	body, err := json.Marshal(drawn)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

func (s *Server) goingRunResults(ctx context.Context, run string, steps []int) ([]going.Result, *apirefusal.AgentRefusal) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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
		return nil, s.GoingAgentFailed(agentwire.CallCall, err)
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
			s.Log().Warn("dispatch: decode a saved agent tool result", append(apirefusal.LogFields(err), "run", run, "step", *step)...)
			return going.Result{Step: *step, Call: 1, Unread: "the saved tool result could not be decoded"}, nil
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
		return nil, s.GoingAgentFailed(agentwire.CallCall, err)
	}
	if size > agentwire.CallBodyLimit {
		return nil, GoingAgentRefusal(apicode.AgentBlockRefused,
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
