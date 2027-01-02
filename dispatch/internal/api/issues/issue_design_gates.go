package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/inbox/inboxsql"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

type issueDesignGates struct {
	Issue       string                 `json:"issue"`
	Gates       []core.IssueDesignGate `json:"gates"`
	Open        *bool                  `json:"open"`
	PublishedAt *time.Time             `json:"published_at"`
}

type issueDesignGateInput struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}

type IssueDesignGatesInput struct {
	Gates *[]issueDesignGateInput `json:"gates" required:"true"`
	Open  json.RawMessage         `json:"open"`
	Actor *model.Actor            `json:"actor"`
}

func gatesOpenSent(raw json.RawMessage) (open *bool, sent bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*bool, error) {
		var open bool
		err := json.Unmarshal(raw, &open)
		return &open, err
	})
}

func (s *Server) putIssueDesignGates(w http.ResponseWriter, r *http.Request) {
	var input IssueDesignGatesInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open, openSent, err := gatesOpenSent(input.Open)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidJSON, "invalid JSON body: open is true, false or null")
		return
	}
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if input.Gates == nil {
		core.WriteError(w, r, apicode.InvalidIssue, fmt.Sprintf(
			"gates is required: the document each design-gate step (%s) records on this issue, or [] for an issue whose gates record none",
			strings.Join(model.GatedStepsKnown, ", ")))
		return
	}
	gates, err := DesignGatesOf(*input.Gates, apiform.LoneCRWarner(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	publication := issuekit.DesignGatePublication{By: writer.Actor, TellsOpen: true, Open: open, OpenPresent: openSent}

	var issue string
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return lockFoundIssueAndRead(ctx, tx, key, issueKeyQuery, &issue)
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	defer tx.Rollback(r.Context())
	if err := refuseDesignGateWriter(r.Context(), tx, writer, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var stored issueDesignGates
	var moved []string
	stored.PublishedAt, stored.Open, moved, err = issuekit.WriteDesignGates(r.Context(), tx, issue, gates, publication)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended := make([]model.Event, 0, len(moved))
	for _, change := range issuekit.DesignGateTaskChanges(issue, moved) {
		event, err := s.AppendEvent(r.Context(), tx, change)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), appended...)
	stored.Issue, stored.Gates = issue, gates
	routing.WriteJSON(w, http.StatusOK, stored)
}

func refuseDesignGateWriter(ctx context.Context, q core.Queryer, writer core.IssueWriter, key string) error {
	defer core.AuthTimeOf(ctx).Span()()
	var project string
	if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		return core.IssueNotFoundOf(err, key)
	}
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	return core.Errorf(apicode.StepWriter,
		"only the Legion daemon of project %s writes the design gates of %s and whether they are open: session %s, on its own broker token that names the project and holds %s",
		project, key, core.LegionDaemonSessionPrefix+project, model.ScopeLegionStatus)
}

func (s *Server) repeatsDesignGates(w http.ResponseWriter, r *http.Request) bool {
	writer, err := s.RequestWriter(r, core.V2Body[PatchIssueV2Input](r).Actor)
	if err == nil {
		err = refuseDesignGateWriter(r.Context(), s.Deps.Store.Pool, writer, r.PathValue("key"))
	}
	if err != nil {
		s.WriteHandlerError(&core.ReplayedRefusal{ResponseWriter: w}, r, err)
		return false
	}
	return true
}

func DesignGatesOf(published []issueDesignGateInput, warn func(string, ...string)) ([]core.IssueDesignGate, error) {
	gates := make([]core.IssueDesignGate, 0, len(published))
	for _, entry := range published {
		gates = append(gates, core.IssueDesignGate(entry))
	}
	for index, gate := range gates {
		// kept for one release: steps-write-admits
		if gate.Step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, gate.Step) {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q is not a design-gate step: gates names %s", gate.Step, strings.Join(model.GatedStepsKnown, ", "))
		}
		if slices.ContainsFunc(gates[:index], func(earlier core.IssueDesignGate) bool { return earlier.Step == gate.Step }) {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q is named twice: gates names each design-gate step once, with the one document that step records", gate.Step)
		}
		if gate.ArtifactID == "" {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q names no document: artifact_id is the document that step's gate recorded", gate.Step)
		}
		if warn != nil {
			warn("artifact_id", gate.ArtifactID)
		}
	}
	// kept for one release: steps-write-admits
	gates = slices.DeleteFunc(gates, func(gate core.IssueDesignGate) bool { return gate.Step == inboxsql.RetiredDecisionsStep })
	slices.SortFunc(gates, func(left, right core.IssueDesignGate) int {
		return slices.Index(model.GatedStepsKnown, left.Step) - slices.Index(model.GatedStepsKnown, right.Step)
	})
	return gates, nil
}
