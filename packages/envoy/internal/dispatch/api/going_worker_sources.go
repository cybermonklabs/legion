package api

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
)

// goingSourceLimit bounds the sources one run's publication is rechecked against, as the saved
// evidence check bounds its own reads.
const goingSourceLimit = 128

// recordReleasedSource keeps what the server released to a worker. The worker's own steps are no
// record of a read: it can receive an answer and never describe it, which is why a publication is
// held to these rows and not to the history the worker chose to write.
func (a *AgentListener) recordReleasedSource(ctx context.Context, run, tool, path string, args json.RawMessage) *agentwire.Error {
	if run == "" || path == "" {
		return nil
	}
	if _, err := a.s.deps.Store.Pool.Exec(ctx, `
		insert into going_run_sources (run_id, tool, arguments, path)
		values ($1::uuid, $2, $3::jsonb, $4)
		on conflict (run_id, tool, path) do nothing
	`, run, tool, argumentsOrNull(args), path); err != nil {
		// A read whose source the server could not record would be a read no later publication
		// is held to, so the answer is withheld rather than released without its record.
		a.s.log().Error("dispatch: record the source released to the command worker", "run", run, "tool", tool, "error", err)
		return goingAgentFailed(agentwire.CallCall, err)
	}
	return nil
}

func argumentsOrNull(args json.RawMessage) any {
	if len(args) == 0 || !json.Valid(args) {
		return nil
	}
	return []byte(args)
}

// confirmWorkerPublication is what a private worker's publication passes before it commits: the
// person's grant, held from here to the commit, and every source the server released to the run,
// read again as the person reads it now. It runs inside the publishing transaction, under the
// lease lock, so an access change either precedes it or follows the commit.
func (a *AgentListener) confirmWorkerPublication(ctx context.Context, tx pgx.Tx, run, token string) error {
	request := agentwire.CallRequest{Run: run, LeaseToken: token}
	caller, refusal := a.authorizeCallOn(ctx, tx, request, true)
	if refusal != nil {
		return refusal
	}
	rows, err := tx.Query(ctx, `
		select tool, arguments, path from going_run_sources
		where run_id = $1::uuid order by released_at limit $2
	`, run, goingSourceLimit+1)
	if err != nil {
		return err
	}
	type released struct {
		tool, path string
		args       json.RawMessage
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (released, error) {
		var s released
		err := row.Scan(&s.tool, &s.args, &s.path)
		return s, err
	})
	if err != nil {
		return err
	}
	if len(sources) > goingSourceLimit {
		return goingAgentRefusal(agentwire.CodeCallRefused, "too many released sources to recheck")
	}
	checked := make(map[string]bool)
	for _, source := range sources {
		// The roster read is compared against the body the run saved, which only the saved
		// evidence check holds; rechecking it from this record alone would refuse every
		// publication of a run that ever read the roster.
		if source.tool == agentwire.ReadRoster {
			continue
		}
		if refusal := a.checkSavedRead(ctx, caller, run, source.tool, source.args, nil, checked); refusal != nil {
			return refusal
		}
	}
	return nil
}

// workerPublicationConfirm is the confirmation a private worker's publication carries, and nil for
// the local Unix fixture, whose caller is the supervisor rather than an untrusted worker.
func (a *AgentListener) workerPublicationConfirm(run, token string) func(context.Context, pgx.Tx) error {
	if a.private == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		return a.confirmWorkerPublication(ctx, tx, run, token)
	}
}
