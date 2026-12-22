package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (s *server) readSubOwnerParts(w http.ResponseWriter, r *http.Request, position completionPosition, head string) (*intake.PartsRead, bool) {
	proof := &intake.PartsRead{Head: head}
	var refusal *intake.Refusal
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		read, refused, err := workflowcore.PartsForTask(ctx, tx, s.records, *position.issue, position.plan, position.task)
		refusal = refused
		if err != nil || refusal != nil {
			return err
		}
		proof.Inputs = make([]intake.PartInput, len(read.Inputs))
		for i, input := range read.Inputs {
			proof.Inputs[i] = intake.PartInput(input)
		}
		proof.Bound = make([]intake.BoundPart, len(read.Bound))
		for i, bound := range read.Bound {
			proof.Bound[i] = intake.BoundPart(bound)
		}
		return nil
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the inline group's parts", "issue", position.issue.Key, "task", position.task)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the group's parts.")
		return nil, false
	}
	if refusal != nil {
		s.writeRefusal(w, r, refusal)
		return nil, false
	}
	clients := map[string]githubrest.Client{}
	for _, input := range proof.Inputs {
		repo := input.Repo
		if repo == "" {
			repo = position.issue.Repo
		}
		joined, err := s.partJoined(r.Context(), clients, repo, input.Head, head)
		if err != nil {
			s.writePartReadFailure(w, r, position.issue.Key, err)
			return nil, false
		}
		if !joined {
			proof.Missing = append(proof.Missing, input.Task)
		}
	}
	if len(proof.Missing) != 0 {
		s.writePartsNotJoined(w, r, proof.Missing)
		return nil, false
	}
	return proof, true
}
