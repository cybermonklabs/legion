package issues

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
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

type issueDesignGatesInput struct {
	Gates *[]issueDesignGateInput `json:"gates" required:"true"`
	Open  *bool                   `json:"open"`
	Actor *model.Actor            `json:"actor"`
}

func (s *Server) putIssueDesignGates(w http.ResponseWriter, r *http.Request) {
	var input issueDesignGatesInput
	body, err := core.DecodeJSONBody(r, &input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var fields map[string]core.JsonMember
	if err := json.Unmarshal(body, &fields); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, openPresent := fields["open"]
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
	publication := core.DesignGatePublication{
		By: writer.Actor, Daemon: provesIssueDaemon(writer.Credential, key), Open: input.Open, OpenPresent: openPresent,
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var issue string
	err = lockFoundIssueAndRead(r.Context(), tx, key, `select key from issues where key = $1`, &issue)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	var stored issueDesignGates
	var moved []string
	stored.PublishedAt, stored.Open, moved, err = core.WriteDesignGates(r.Context(), tx, issue, gates, publication)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended := make([]model.Event, 0, len(moved))
	for _, change := range core.DesignGateTaskChanges(issue, moved) {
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
	core.WriteJSON(w, http.StatusOK, stored)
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
