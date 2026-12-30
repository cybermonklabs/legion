package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func parseAnswerPrecondition(field string, raw json.RawMessage) (value *string, provided bool, err error) {
	return core.DecodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, core.Errorf(apicode.InvalidAnswer, "%s must be an RFC3339 timestamp or null", field)
		}
		return &text, nil
	})
}

func parseReplacesAnswer(raw json.RawMessage) (*time.Time, error) {
	text, _, err := parseAnswerPrecondition("expected_answer_at", raw)
	if err != nil || text == nil {
		return nil, err
	}
	value, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return nil, core.Errorf(apicode.InvalidAnswer, "expected_answer_at must be an RFC3339 timestamp or null")
	}
	return &value, nil
}

type answerAskInput struct {
	Selected         []string        `json:"selected"`
	Text             *string         `json:"text"`
	ExpectedEditedAt json.RawMessage `json:"expected_edited_at" required:"true"`
	ExpectedAnswerAt json.RawMessage `json:"expected_answer_at"`
	Actor            *model.Actor    `json:"actor"`
}

func (s *server) answerAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input answerAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var people []string
	ask, ok := s.recordAnswer(w, r, actor, input, nil, &people)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.AskMentionResponse{ShapedAsk: core.NewShapedAsk(ask, core.WantsDisplayTrees(r)), People: people})
}

func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request, actor model.Actor, input answerAskInput, readBack core.AskReadBack, people *[]string) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "an answer") {
		return model.Ask{}, false
	}
	actor, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	if input.Text != nil {
		lined := pmdoc.LineFeeds(*input.Text)
		input.Text = &lined
		if length := text.Units16(lined); length > contracts.DispatchEventBodyMax {
			core.CapExceeded(w, r, "text", length, contracts.DispatchEventBodyMax)
			return model.Ask{}, false
		}
	}
	expectedEditedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !provided {
		core.WriteError(w, r, apicode.AskRevisionRequired, "expected_edited_at is required")
		return model.Ask{}, false
	}
	replacesAnswer, err := parseReplacesAnswer(input.ExpectedAnswerAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	approveOnly := credential.ApproveOnly
	var named core.CommentParties
	if input.Text != nil && !approveOnly {
		core.ReadBodyParties(&named, map[string]struct{}{}, pmdoc.ReadBodyReferences(*input.Text, s.Deps.Origins))
		named.Targets = s.answerPartiesReached(r.Context(), actor, r.PathValue("id"), named.Targets)
	}
	transition := core.AnswerTransition(actor, input.Selected, input.Text, core.AnswerOptions{
		Revision:       &core.AnswerRevision{EditedAt: expectedEditedAt},
		ReplacesAnswer: replacesAnswer,
		NamedTargets:   named.Targets,
		WriteBlock: func(ctx context.Context, tx pgx.Tx, ask model.Ask, answer model.AskAnswer) error {
			if ask.BlockID == nil {
				return nil
			}
			if err := s.Deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
				return err
			}
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			ask.State, ask.Answer = asks.StateAnswered, &answer
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			return s.Deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
		},
	})
	applyAnswer := transition.Apply
	transition.Apply = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
		if err := approveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return model.Ask{}, err
		}
		if err := approvalAnswerRefusal(ask, actor); err != nil {
			return model.Ask{}, err
		}
		written, err := applyAnswer(ctx, tx, ledger, ask, held)
		if err != nil {
			return model.Ask{}, err
		}
		if err := core.QueuePersonMentions(ctx, tx, ledger, inbox.MentionWrite{
			ThreadID: written.ID, Kind: "ask", ItemKind: "ask", IssueKey: written.IssueKey, ArtifactID: written.ArtifactID,
			ID: written.ID, At: written.Answer.At, Author: actor,
		}, named.People, nil, people); err != nil {
			return model.Ask{}, err
		}
		return written, nil
	}
	transition.After = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) ([]*model.Event, error) {
		if ask.Kind != "approval" {
			return nil, nil
		}
		state, reason, err := core.ReviewFromAnswer(input.Selected, input.Text)
		if err != nil {
			return nil, err
		}
		artifact, err := s.LoadArtifact(ctx, tx, ask.Approval.ArtifactID)
		if err != nil {
			return nil, err
		}
		lead := ask.Approval.Document(artifact.ID)
		if lead == nil {
			return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", ask.ID, artifact.ID)
		}
		_, reviewEvents, err := s.QueueApprovalReviews(ctx, tx, ledger, artifact, ask.Approval, *lead, state, actor, reason, new(ask.ID))
		if err != nil {
			return nil, err
		}
		return reviewEvents, nil
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, transition, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func approvalAnswerRefusal(ask model.Ask, actor model.Actor) error {
	if ask.Kind == "approval" && !actor.Act.Holds(model.ScopeApprove) {
		return core.MissingScopeError(model.ScopeApprove,
			"this request's credential does not hold the approve scope, which answering an approval request requires")
	}
	return nil
}

// answerPartiesReached drops from named each Legion role whose project this answer's writer does
// not see. A read it needs that fails drops nobody: the answer names the parties it named, as it
// did before this rule, rather than taking a fault of one read for a refusal.
func (s *server) answerPartiesReached(ctx context.Context, actor model.Actor, askID string, named []string) []string {
	if len(named) == 0 {
		return named
	}
	writer := postWriter{author: actor}
	ask, err := s.loadAsk(ctx, s.Deps.Store.Pool, askID)
	if err != nil {
		slog.Warn("dispatch: read the request an answer names its parties on; every party it names stands",
			"ask", askID, "error", err)
		return named
	}
	writer.issueKey, writer.artifactID = ask.IssueKey, ask.ArtifactID
	reached := slices.DeleteFunc(named, func(target string) bool {
		route, err := model.ParseRoute(target)
		if err != nil || route.Kind != "role" {
			return false
		}
		_, _, reached, err := s.roleReach(ctx, writer, route.ID)
		if err != nil {
			slog.Warn("dispatch: a read the writer rule of a Legion role needs failed; the party this answer names stands",
				"ask", askID, "role", route.ID, "error", err)
			return false
		}
		return !reached
	})
	if len(reached) == 0 {
		return nil
	}
	return reached
}

type resolveAskInput struct {
	Kind   string       `json:"kind" required:"true"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) resolveAsk(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input resolveAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind == "session" && actsAsPerson(r) && !s.requireAskReads(w, r) {
		return
	}
	if actor, ok = s.askCloser(w, r, actor, input.Actor, func() (model.Actor, error) {
		ask, err := s.loadAsk(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
		return ask.Author, err
	}); !ok {
		return
	}
	ask, ok := s.recordResolution(w, r, actor, input.Kind, input.Reason, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(ask, core.WantsDisplayTrees(r)))
}

func (s *server) askCloser(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor, author func() (model.Actor, error)) (model.Actor, bool) {
	if actor.Kind != "session" || !actsAsPerson(r) {
		return actor, true
	}
	asker, err := author()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if asker.SameAs(actor) {
		return actor, true
	}
	return s.personWithAgent(w, r, supplied)
}

func (s *server) recordResolution(w http.ResponseWriter, r *http.Request, actor model.Actor, kind, reason string, readBack core.AskReadBack) (model.Ask, bool) {
	kind = strings.TrimSpace(kind)
	reason = strings.TrimSpace(pmdoc.LineFeeds(reason))
	if kind != "retracted" && kind != "resolved" {
		core.WriteError(w, r, apicode.InvalidResolution,
			`resolution kind must be "retracted" or "resolved", not `+strconv.Quote(kind))
		return model.Ask{}, false
	}
	if reason == "" {
		core.WriteError(w, r, apicode.InvalidResolution, "resolution requires a kind and reason")
		return model.Ask{}, false
	}
	if length := text.Units16(reason); length > contracts.DispatchEventBodyMax {
		core.CapExceeded(w, r, "reason", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	if strings.HasPrefix(reason, docs.SettlementRetractionReason) {
		core.WriteError(w, r, apicode.InvalidResolution,
			"reason may not begin with "+strconv.Quote(docs.SettlementRetractionReason)+", which marks a retraction the document's settlement wrote")
		return model.Ask{}, false
	}
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	pod := credential.PersonPod
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, core.AskTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if ask.Kind == "approval" && actor.Kind == "session" && !ask.Author.SameAs(actor) {
				if pod {
					return model.Ask{}, core.Errorf(apicode.PersonPodToken,
						"this request's credential is a person's pod's token, which acts for its person but is not that person, and closing another session's approval request is the person's own decision: nothing was recorded")
				}
				return model.Ask{}, core.Errorf(apicode.NotAuthor,
					"only the session that asked for an approval request, or a credential holding the person scope, may resolve or retract it")
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolution(ctx, tx, ask, kind, reason, actor, held)
		},
	}, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) writeClosedBlockState(ctx context.Context, ask model.Ask, actor model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if err := s.Deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
		return err
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	ask.State = asks.StateResolved
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	return s.Deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
}

type declineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) declineAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input declineAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ask, ok := s.recordDecline(w, r, actor, input, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(ask, core.WantsDisplayTrees(r)))
}

func (s *server) recordDecline(w http.ResponseWriter, r *http.Request, actor model.Actor, input declineAskInput, readBack core.AskReadBack) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "a decline") {
		return model.Ask{}, false
	}
	actor, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	note := ""
	if input.Note != nil {
		note = strings.TrimSpace(pmdoc.LineFeeds(*input.Note))
	}
	if length := text.Units16(note); length > contracts.DispatchEventBodyMax {
		core.CapExceeded(w, r, "note", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, core.AskTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if ask.Kind == "approval" {
				return model.Ask{}, core.Errorf(apicode.AskNotDeclinable,
					"an approval request is answered with %s or %s; it is not declined",
					docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			var declinedAt time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&declinedAt); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolutionAt(ctx, tx, ask, model.AskResolutionDeclined, note, actor, declinedAt.UTC(), held)
		},
	}, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) closeAsk(ctx context.Context, id string, actor model.Actor, transition core.AskTransition, readBack core.AskReadBack) (model.Ask, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.Ask{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	ask, events, err := s.CloseAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err != nil {
		return model.Ask{}, err
	}
	if err := readBack.Commit(ctx, ledger, ask.ID); err != nil {
		return model.Ask{}, err
	}
	s.Publish(ctx, core.AppendedEvents(events...)...)
	return ask, nil
}
