package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (b *planBackend) domainAsk(ctx context.Context, ref string) (model.Ask, error) {
	target, err := b.ask(ctx, ref)
	if err != nil {
		return model.Ask{}, err
	}
	ask, err := b.server.loadAsk(ctx, b.q, target.ID)
	return ask, goingPlanPermission(err)
}

func (b *planBackend) observeAskAnswer(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	var args struct {
		Ask      string   `json:"ask"`
		EditedAt string   `json:"edited_at"`
		Options  []string `json:"options"`
		Text     *string  `json:"text"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return goingplan.Observation{}, err
	}
	ask, err := b.domainAsk(ctx, args.Ask)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if ask.State != "open" || ask.Kind == "approval" {
		return goingplan.Observation{}, goingplan.Refusal{Reason: "the ask is no longer open for an answer"}
	}
	revision := "null"
	if ask.EditedAt != nil {
		revision = *ask.EditedAt
	}
	if args.EditedAt != revision {
		return goingplan.Observation{}, goingplan.Refusal{Reason: "the question changed since it was read"}
	}
	if (!ask.Multiple && len(args.Options) > 1) || !selectedOptions(ask.Options, args.Options) {
		return goingplan.Observation{}, goingplan.Refusal{Reason: "the selected options are not valid for this ask"}
	}
	return goingplan.Observation{
		Item: ask.ID, Issue: deref(ask.IssueKey), Fields: []string{"answer"},
		Before: goingValue(map[string]any{"question": ask.Question, "edited_at": ask.EditedAt, "state": ask.State}),
		After:  goingValue(map[string]any{"text": args.Text, "selected": args.Options}),
	}, nil
}

type goingReviewBase struct {
	Document  string                      `json:"document"`
	Version   int                         `json:"version"`
	Ask       string                      `json:"ask,omitempty"`
	EditedAt  *string                     `json:"edited_at,omitempty"`
	Documents []model.AskApprovalDocument `json:"documents,omitempty"`
}

func reviewBase(artifact model.Artifact, version int, open *model.Ask) goingReviewBase {
	base := goingReviewBase{Document: artifact.Name, Version: version}
	if open != nil && open.Approval != nil {
		base.Ask, base.EditedAt, base.Documents = open.ID, open.EditedAt, open.Approval.Documents
		if document := open.Approval.Document(artifact.ID); document != nil {
			base.Version = document.Version
		}
	}
	return base
}

func (b *planBackend) observeDocumentReview(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	var args struct {
		Issue    string `json:"issue"`
		Artifact string `json:"artifact"`
		Version  int    `json:"version"`
		Verdict  string `json:"verdict"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return goingplan.Observation{}, err
	}
	issue, artifact, err := b.document(ctx, args.Issue, args.Artifact)
	if err != nil {
		return goingplan.Observation{}, err
	}
	version, err := settledVersionNumber(ctx, b.q, artifact.ID)
	if err != nil {
		return goingplan.Observation{}, err
	}
	open, err := docs.OpenApprovalAsk(ctx, b.q, artifact.ID)
	if err != nil {
		return goingplan.Observation{}, err
	}
	base := reviewBase(artifact, version, open)
	if base.Version < 1 || args.Version != base.Version {
		return goingplan.Observation{}, goingplan.Refusal{Reason: "the version to review changed since it was read"}
	}
	for _, covered := range base.Documents {
		if _, _, err := b.document(ctx, issue.Key, covered.ArtifactID); err != nil {
			return goingplan.Observation{}, err
		}
	}
	return goingplan.Observation{
		Item: artifact.ID, Issue: issue.Key, Fields: []string{"review"},
		Before: goingValue(base),
		After:  goingValue(map[string]string{"state": args.Verdict, "reason": args.Reason}),
	}, nil
}

func (s *server) goingDomainCandidates(ctx context.Context, doer GoingDoer, person model.Actor, tool string, raw json.RawMessage) (agentwire.CallAnswer, []string, error) {
	var target map[string]string
	invalid := func() (agentwire.CallAnswer, []string, error) {
		return agentwire.CallAnswer{}, nil, GoingArgumentError{Action: tool, Reason: "name an exact ask, or an issue and its document"}
	}
	if err := json.Unmarshal(raw, &target); err != nil || len(target) < 1 || len(target) > 2 {
		return invalid()
	}
	issue := target["issue"]
	if tool == "dispatch_answer" {
		switch {
		case len(target) == 1 && text.IsIssueKey(issue):
			path := goingCandidatePath(goingtools.IssueAsks, map[string]string{"key": issue})
			answer, err := goingGetCandidate(ctx, doer, path, url.Values{"state": {"open"}, "limit": {"20"}})
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				return answer, nil, err
			}
			var asks page[model.Ask]
			if err := json.Unmarshal(answer.Body, &asks); err != nil {
				return answer, nil, err
			}
			if len(asks.Items) < asks.Total {
				answer.Cut, answer.Body = true, nil
				return answer, nil, nil
			}
			return goingAskCandidates(answer, asks.Items, []string{"/api/v2/issues/" + issue})
		case len(target) == 1:
			id, ok := postgresUUID(target["ask"])
			if !ok {
				return invalid()
			}
			path := goingCandidatePath(goingtools.Ask, map[string]string{"id": id})
			answer, err := goingGetCandidate(ctx, doer, path, nil)
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				return answer, nil, err
			}
			var ask model.Ask
			if err := json.Unmarshal(answer.Body, &ask); err != nil || ask.ID != id {
				return answer, nil, errors.New("the ask read did not return its target")
			}
			return goingAskCandidates(answer, []model.Ask{ask}, nil)
		default:
			return invalid()
		}
	}
	if !text.IsIssueKey(issue) || len(target) == 2 && strings.TrimSpace(target["artifact"]) == "" {
		return invalid()
	}
	answer, err := s.goingCandidateRead(ctx, doer, person, "dispatch_doc_read", raw)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return answer, nil, err
	}
	var doc artifactV2
	if err := json.Unmarshal(answer.Body, &doc); err != nil {
		return answer, nil, err
	}
	if doc.ID == "" || doc.IssueKey == nil || *doc.IssueKey != issue || doc.LatestVersion == nil {
		return agentwire.CallAnswer{Status: http.StatusNotFound}, nil, nil
	}
	open, err := docs.OpenApprovalAsk(ctx, s.deps.Store.Pool, doc.ID)
	if err != nil {
		return answer, nil, err
	}
	base := reviewBase(model.Artifact{ID: doc.ID, Name: doc.Name}, *doc.LatestVersion, open)
	answer.ETag = ""
	answer.Body, err = json.Marshal(struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version int    `json:"version"`
	}{doc.ID, doc.Name, base.Version})
	return answer, []string{"/api/v2/issues/" + issue}, err
}

func goingAskCandidates(answer agentwire.CallAnswer, asks []model.Ask, paths []string) (agentwire.CallAnswer, []string, error) {
	type candidate struct {
		ID       string            `json:"id"`
		Question string            `json:"question"`
		EditedAt *string           `json:"edited_at"`
		Multiple bool              `json:"multiple"`
		Options  []model.AskOption `json:"options"`
	}
	rows := make([]candidate, 0, len(asks))
	for _, ask := range asks {
		if _, valid := postgresUUID(ask.ID); !valid {
			return answer, nil, errors.New("the ask read returned an invalid target")
		}
		if ask.State == "open" && ask.Kind != "approval" {
			rows = append(rows, candidate{ask.ID, ask.Question, ask.EditedAt, ask.Multiple, ask.Options})
			paths = append(paths, goingCandidatePath(goingtools.Ask, map[string]string{"id": ask.ID}))
		}
	}
	var err error
	answer.ETag = ""
	answer.Body, err = json.Marshal(rows)
	if len(answer.Body) > agentwire.CallBodyLimit {
		answer.Cut, answer.Body = true, nil
	}
	return answer, paths, err
}
