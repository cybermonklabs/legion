package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
)

// block is the block frame of an answer's structured reply, and false where the answer draws
// none (R3): no structured reply or kind none; a block of a kind the words do not name; a kind
// outside the seven or a spec that does not parse against its kind's schema (going.ParseBlock); a
// read the run may not make; a read that refuses or fails; or a read whose answer cannot fill the
// block, a chart of fewer than two points among them (going.Block.Fill). The server runs the read
// the spec names with the spec's arguments, as the run's author, and every number the frame
// carries is a value that read returned. A dropped block costs the answer nothing: it stays prose
// and links.
func (g *goingReadRun) block(ctx context.Context, final *going.Final, words string) (going.BlockData, bool) {
	if final == nil {
		return going.BlockData{}, false
	}
	block, err := going.ParseBlock(final.Block)
	if errors.Is(err, going.ErrNoBlock) {
		return going.BlockData{}, false
	}
	if err != nil {
		slog.Info("dispatch going: the answer's block was dropped", "kind", final.Block.Kind, "reason", err.Error())
		return going.BlockData{}, false
	}
	if !going.Drawn(block.Kind, words) {
		slog.Info("dispatch going: the answer's block was dropped", "kind", block.Kind, "reason", "the words name no block of that kind")
		return going.BlockData{}, false
	}
	read, held := g.funcs[block.Source]
	if !held {
		slog.Info("dispatch going: the answer's block was dropped", "kind", block.Kind, "reason", "the run may not make the read it names", "source", block.Source)
		return going.BlockData{}, false
	}
	answer, err := read(ctx, block.Params)
	if err != nil {
		var refused *going.ReadRefusal
		if errors.As(err, &refused) {
			slog.Info("dispatch going: the answer's block was dropped", "kind", block.Kind, "reason", "its read was refused", "source", block.Source)
		} else {
			slog.Warn("dispatch going: the read a block names failed, so the block was dropped", "kind", block.Kind, "source", block.Source, "error", err)
		}
		return going.BlockData{}, false
	}
	data, err := block.Fill(answer)
	if err != nil {
		slog.Info("dispatch going: the answer's block was dropped", "kind", block.Kind, "reason", err.Error())
		return going.BlockData{}, false
	}
	return data, true
}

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
func (a *AgentListener) blockCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	block, err := going.ParseRunBlock(request.Block)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBlockRefused, "%v", err)
	}
	results, refusal := a.s.goingRunResults(ctx, request.Run, block.StepNumbers())
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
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

// goingRunResults is the saved tool result of each of steps of run, as the agent saved it
// (agent.ReadSavedResult): the whole answer of its call where the step keeps it, and otherwise
// what the model was told of it. A step keeps that whole answer in its column whole, which no
// other read names, and its body without it, so the read puts it back in the body as the agent
// sent it, its member whole, read as JSON. The column is json, which keeps the bytes the agent
// sent, so the whole answers of steps hold at most agentwire.CallBodyLimit bytes in all, counted
// as the agent sent them: the statement adds up the lengths of their text before it gives one
// back, and past the limit it gives back each body without its whole answer, and the read refuses
// the block BLOCK_REFUSED, naming a narrower read of each tool whose step keeps one, which answers
// fewer rows (agent.NarrowerRead). So a block holds at most that many bytes of whole answers, and
// the calls the server answers at once hold at most that many each. A result the server cut is
// not whole, and names the narrower read of its tool, which answers fewer rows; nor is one whose
// step keeps only the first bytes the model was given. A step that holds no call's answer is a
// result saying why, and a step the run did not save is none. A read that fails is refused as the
// server's own failure.
func (s *server) goingRunResults(ctx context.Context, run string, steps []int) ([]going.Result, *agentwire.Error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with named as (
			select step, body, whole, coalesce(sum(octet_length(whole::text)) over (), 0) as wholes
			from going_run_steps where run_id = $1::uuid and kind = $2 and step = any($3::int[])
		)
		select step, whole is not null, wholes,
		  case when whole is null or wholes > $4 then body else body || jsonb_build_object('whole', whole) end
		from named order by step
	`, run, agentwire.StepTool, steps, agentwire.CallBodyLimit)
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallCall, fmt.Errorf("read the saved tool steps of run %s: %w", run, err))
	}
	// wholes is the size of the steps' whole answers in all, which every row gives, and kept the
	// tool of each step that keeps one, each once, in the steps' order.
	var wholes int64
	var kept []string
	results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (going.Result, error) {
		var step int
		var keeps bool
		var body []byte
		if err := row.Scan(&step, &keeps, &wholes, &body); err != nil {
			return going.Result{}, err
		}
		saved, err := agent.ReadSavedResult(body)
		if err != nil {
			return going.Result{Step: step, Call: 1, Unread: err.Error()}, nil
		}
		if keeps && !slices.Contains(kept, saved.Tool) {
			kept = append(kept, saved.Tool)
		}
		result := going.Result{Step: step, Call: saved.Call, Tool: saved.Tool, Arguments: saved.Arguments, Status: saved.Status, Body: saved.Body}
		switch {
		case saved.Cut:
			result.NotWhole = fmt.Sprintf("was cut by the server at %d bytes, and what it held past them is not saved; a narrower read, which answers fewer rows, is %s",
				agentwire.CallBodyLimit, agent.NarrowerRead(saved.Tool))
		case saved.Shortened:
			result.NotWhole = "holds only the first bytes of it you were given, which is all the step saved"
		}
		return result, nil
	})
	if err != nil {
		return nil, goingAgentFailed(agentwire.CallCall, err)
	}
	if wholes > agentwire.CallBodyLimit {
		narrower := make([]string, len(kept))
		for i, tool := range kept {
			narrower[i] = agent.NarrowerRead(tool)
		}
		return nil, goingAgentRefusal(agentwire.CodeBlockRefused,
			"the whole answers of the steps this block names hold %d bytes, past the %d bytes one block reads, so it reads none of them. Read fewer rows and ask for the block again naming those steps; a narrower read, which answers fewer rows, is %s",
			wholes, agentwire.CallBodyLimit, strings.Join(narrower, "; or "))
	}
	return results, nil
}
