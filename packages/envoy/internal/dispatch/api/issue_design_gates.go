package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueDesignGate struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec"`
	ArtifactID string `json:"artifact_id"`
	Holds      *bool  `json:"holds"`
}

type issueDesignGates struct {
	Issue       string            `json:"issue"`
	Gates       []issueDesignGate `json:"gates"`
	Open        *bool             `json:"open"`
	PublishedAt *time.Time        `json:"published_at"`
}

type issueDesignGateInput struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}

type issueDesignGatesInput struct {
	Gates *[]issueDesignGateInput `json:"gates" required:"true"`
	Open  *bool                   `json:"open"`
	Actor *model.Actor            `json:"actor"`
}

func (s *server) putIssueDesignGates(w http.ResponseWriter, r *http.Request) {
	var input issueDesignGatesInput
	body, err := decodeJSONBody(r, &input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var fields map[string]jsonMember
	if err := json.Unmarshal(body, &fields); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, openPresent := fields["open"]
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if input.Gates == nil {
		writeError(w, r, apicode.InvalidIssue, fmt.Sprintf(
			"gates is required: the document each design-gate step (%s) records on this issue, or [] for an issue whose gates record none",
			strings.Join(model.GatedStepsKnown, ", ")))
		return
	}
	gates, err := validDesignGates(r, *input.Gates)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	publication := designGatePublication{
		by: writer.actor, daemon: provesIssueDaemon(writer.credential, key), open: input.Open, openPresent: openPresent,
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var issue string
	if err := store.LockOwnerAndRead(r.Context(), tx, store.IssueOwner(r.PathValue("key")), `
		select key from issues where key = $1
	`, []any{r.PathValue("key")}, &issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", r.PathValue("key")))
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	var stored issueDesignGates
	stored.PublishedAt, stored.Open, err = writeDesignGates(r.Context(), tx, issue, gates, publication)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stored.Issue, stored.Gates = issue, gates
	WriteJSON(w, http.StatusOK, stored)
}

func validDesignGates(r *http.Request, published []issueDesignGateInput) ([]issueDesignGate, error) {
	gates, err := designGatesOf(published)
	if err != nil {
		return nil, err
	}
	for _, gate := range published {
		warnOfALoneCR(r, "artifact_id", gate.ArtifactID)
	}
	return gates, nil
}

// designGatesOf is validDesignGates' decision, which a capability check of a PATCH makes too
// (judgeIssuePatch): published as the set its write stores, or its 400 INVALID_ISSUE.
func designGatesOf(published []issueDesignGateInput) ([]issueDesignGate, error) {
	gates := make([]issueDesignGate, 0, len(published))
	for _, entry := range published {
		gates = append(gates, issueDesignGate(entry))
	}
	for index, gate := range gates {
		// kept for one release: steps-write-admits
		if gate.Step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, gate.Step) {
			return nil, errorf(apicode.InvalidIssue,
				"%q is not a design-gate step: gates names %s", gate.Step, strings.Join(model.GatedStepsKnown, ", "))
		}
		if slices.ContainsFunc(gates[:index], func(earlier issueDesignGate) bool { return earlier.Step == gate.Step }) {
			return nil, errorf(apicode.InvalidIssue,
				"%q is named twice: gates names each design-gate step once, with the one document that step records", gate.Step)
		}
		if gate.ArtifactID == "" {
			return nil, errorf(apicode.InvalidIssue,
				"%q names no document: artifact_id is the document that step's gate recorded", gate.Step)
		}
	}
	// kept for one release: steps-write-admits
	gates = slices.DeleteFunc(gates, func(gate issueDesignGate) bool { return gate.Step == inboxsql.RetiredDecisionsStep })
	slices.SortFunc(gates, func(left, right issueDesignGate) int {
		return slices.Index(model.GatedStepsKnown, left.Step) - slices.Index(model.GatedStepsKnown, right.Step)
	})
	return gates, nil
}

type designGatePublication struct {
	by          model.Actor
	daemon      bool
	open        *bool
	openPresent bool
}

func writeDesignGates(ctx context.Context, tx pgx.Tx, issue string, gates []issueDesignGate, publication designGatePublication) (*time.Time, *bool, error) {
	found, err := readDesignGateRecord(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	left := designGateRecord{gates: gates, open: found.open, openPresent: found.openPresent}
	if publication.daemon {
		left.open, left.openPresent = publication.open, publication.openPresent
	}
	steps := make([]string, len(gates))
	documents := make([]string, len(gates))
	holds := make([]*bool, len(gates))
	for index, gate := range gates {
		steps[index] = gate.Step
		documents[index] = gate.ArtifactID
		holds[index] = gate.Holds
	}
	if _, err := tx.Exec(ctx, `
		delete from design_gates where issue = $1 and not (step = any($2::text[]))
	`, issue, steps); err != nil {
		return nil, nil, err
	}
	by, err := encodeJSON(publication.by)
	if err != nil {
		return nil, nil, err
	}
	args := []any{issue}
	var writes []string
	if len(gates) > 0 {
		writes = append(writes, `gates as (
			insert into design_gates (issue, step, artifact_id, holds)
			select $1::text, published.step, published.artifact_id, published.holds
			from unnest($2::text[], $3::text[], $4::boolean[]) as published(step, artifact_id, holds)
			on conflict (issue, step) do update set artifact_id = excluded.artifact_id, holds = excluded.holds
		)`)
		args = append(args, steps, documents, holds)
	}
	if !left.equal(found) {
		writes = append(writes, `changed as (insert into design_gate_changes (issue) values ($1::text))`)
	}
	with := ""
	if len(writes) > 0 {
		with = "with " + strings.Join(writes, ", ") + "\n\t\t"
	}
	at := func(offset int) string { return fmt.Sprintf("$%d", len(args)+offset) }
	var statement string
	if publication.daemon {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),` + at(1) + `::boolean,` + at(2) + `::boolean,` + at(3) + `)
		on conflict(issue) do update set published_at=excluded.published_at,open=excluded.open,open_present=excluded.open_present,published_by=excluded.published_by
		returning published_at, open`
		args = append(args, publication.open, publication.openPresent, by)
	} else {
		statement = with + `insert into design_gate_publications(issue,published_at,open,open_present,published_by)
		values($1,clock_timestamp(),null,false,` + at(1) + `)
		on conflict(issue) do update set issue=design_gate_publications.issue
		returning published_at, open`
		args = append(args, by)
	}
	var publishedAt time.Time
	var open *bool
	if err := tx.QueryRow(ctx, statement, args...).Scan(&publishedAt, &open); err != nil {
		return nil, nil, err
	}
	return &publishedAt, open, nil
}
