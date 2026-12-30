package core

import (
	"context"

	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AskTransition struct {
	EventType      string
	ReplacesAnswer *time.Time
	Apply          func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error)
	Payload        func(model.AskEventPayload) any
	After          func(context.Context, pgx.Tx, *docs.Ledger, model.Ask) ([]*model.Event, error)
}

type AnswerRevision struct {
	EditedAt *string
}

type AnswerOptions struct {
	Revision       *AnswerRevision
	ReplacesAnswer *time.Time
	WriteBlock     func(context.Context, pgx.Tx, model.Ask, model.AskAnswer) error
	NamedTargets   []string
}

func AnswerTransition(actor model.Actor, selected []string, text *string, options AnswerOptions) AskTransition {
	var previousAnswer *model.AskAnswer
	return AskTransition{
		EventType:      "ask.answered",
		ReplacesAnswer: options.ReplacesAnswer,
		Apply: func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if options.Revision != nil && !StringPointersEqual(options.Revision.EditedAt, ask.EditedAt) {
				return model.Ask{}, Errorf(
					apicode.AskEdited,
					"the question changed after you reviewed it; review the latest version and confirm your answer",
				)
			}
			if ask.State == "answered" {
				switch {
				case ask.Kind == "approval":
					return model.Ask{}, Errorf(apicode.AskApprovalReview, "an approval is a review of a document version; record a new review on the document instead")
				case !ask.Answer.At.Equal(*options.ReplacesAnswer):
					return model.Ask{}, Errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
				case model.CanonicalLogin(ask.Answer.User) != model.CanonicalLogin(actor.ID):
					return model.Ask{}, Errorf(apicode.NotAnswerer, "only the person who gave the current answer may change it")
				}
				previousAnswer = ask.Answer
			}
			hasText := text != nil && strings.TrimSpace(*text) != ""
			switch ask.Kind {
			case "approval":
				if _, _, err := ReviewFromAnswer(selected, text); err != nil {
					return model.Ask{}, err
				}
			default:
				if !ask.Multiple && len(selected) > 1 {
					return model.Ask{}, Errorf(apicode.InvalidAnswer, "single-select asks accept at most one selected answer")
				}
				if len(selected) > 0 && !selectedOptions(ask.Options, selected) {
					return model.Ask{}, Errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
				}
				if len(selected) == 0 && !hasText {
					return model.Ask{}, Errorf(apicode.InvalidAnswer, "answer requires a selected option or free-text answer")
				}
			}
			if selected == nil {
				selected = []string{}
			}
			answeredAt, err := ledger.Now(ctx)
			if err != nil {
				return model.Ask{}, err
			}
			answer := model.AskAnswer{User: actor.ID, Selected: selected, Text: text, At: answeredAt.UTC(), Act: actor.Act}
			if options.WriteBlock != nil {
				if err := options.WriteBlock(ctx, tx, ask, answer); err != nil {
					return model.Ask{}, err
				}
			}
			change := asks.Answered(answer)
			change.Who, change.At, change.Held = actor, answer.At, held
			settled, err := ledger.Asks.PlanSettle(ctx, ask.ID, change)
			if err != nil {
				return model.Ask{}, err
			}
			if err := ledger.Queue(settled.Queue); err != nil {
				return model.Ask{}, err
			}
			ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
			return ask, nil
		},
		Payload: func(payload model.AskEventPayload) any {
			return model.AskAnsweredEventPayload{
				AskEventPayload: payload,
				PreviousAnswer:  previousAnswer,
				NamedTargets:    options.NamedTargets,
			}
		},
	}
}

func (s *Server) CloseAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, locked LockedAsk, actor model.Actor, transition AskTransition) (model.Ask, []*model.Event, error) {
	var held graphstore.Uncaused
	ask, scope, blockHeld, err := s.transitionAskTx(ctx, tx, ledger, locked.id, transition, &held)
	if err != nil {
		return model.Ask{}, nil, err
	}
	if login := DirectPersonLogin(actor); login != "" {
		var closedAt *time.Time
		switch {
		case transition.EventType == "ask.answered" && ask.Answer != nil && login == model.CanonicalLogin(ask.Answer.User):
			closedAt = &ask.Answer.At
		case ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionDeclined:
			closedAt = &ask.Resolution.At
		}
		if closedAt != nil {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				queueOwnReplyDismissal(ctx, b, login, ask.ID, *closedAt)
				return nil
			}); err != nil {
				return model.Ask{}, nil, err
			}
		}
	}
	at := refs.AskPartsAt(ask)
	changes, err := s.QueueAskParts(ctx, ledger, ask, refs.AskIndexedText(ask, blockHeld), nil, at, false, model.ReferenceChanges{})
	if err != nil {
		return model.Ask{}, nil, err
	}
	base := model.NewAskEventPayload(ask, changes, scope)
	payload := any(base)
	if transition.Payload != nil {
		payload = transition.Payload(base)
	}
	event, err := s.QueueLoggedEvent(ledger, OwnerOf(ask.IssueKey, ask.ArtifactID).Event(
		transition.EventType, actor, payload,
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		return model.Ask{}, nil, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.Ask{}, nil, err
	}
	events := []*model.Event{event}
	if transition.After != nil {
		more, err := transition.After(ctx, tx, ledger, ask)
		if err != nil {
			return model.Ask{}, nil, err
		}
		events = append(events, more...)
	}
	return ask, events, nil
}

const askOwnerForTransitionQuery = `
		select ` + AskOwnerColumns + `,
			case when not ` + events.AskOpenedEventExistsSQL + ` then a.id::text end
		` + AskOwnerByID

func (s *Server) loadAskOwnerForTransition(ctx context.Context, tx pgx.Tx, askID string) (Owner, error) {
	if HidesID(ctx, askID) {
		return Owner{}, pgx.ErrNoRows
	}
	var issueKey, artifactID, missingIdentityOf *string
	if err := tx.QueryRow(ctx, askOwnerForTransitionQuery, askID).Scan(&issueKey, &artifactID, &missingIdentityOf); err != nil {
		return Owner{}, err
	}
	if missingIdentityOf != nil {
		return Owner{}, MissingAskOpenedEvent(*missingIdentityOf)
	}
	return OwnerOf(issueKey, artifactID), nil
}

type LockedAsk struct{ id string }

func (s *Server) LockAskForTransition(ctx context.Context, tx pgx.Tx, id string) (LockedAsk, error) {
	own, err := s.loadAskOwnerForTransition(ctx, tx, id)
	if err != nil {
		return LockedAsk{}, err
	}
	if err := s.RequireOpenOwner(ctx, tx, own); err != nil {
		return LockedAsk{}, err
	}
	return LockedAsk{id: id}, nil
}

func (s *Server) transitionAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string, transition AskTransition, held *graphstore.Uncaused) (model.Ask, string, bool, error) {
	ask, document, scope, blockHeld, err := readTransitionAsk(ctx, tx, ledger, id)
	if err != nil {
		return model.Ask{}, "", false, err
	}
	if err := document.DeletedError(); err != nil {
		return model.Ask{}, "", false, err
	}
	switch ask.State {
	case "open":
		if transition.ReplacesAnswer != nil {
			return model.Ask{}, "", false, Errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
		}
	case "answered":
		switch {
		case transition.EventType != "ask.answered":
			return model.Ask{}, "", false, Errorf(apicode.AskAnswered, "ask is already answered")
		case transition.ReplacesAnswer == nil:
			return model.Ask{}, "", false, Errorf(apicode.AskClosed, "ask is already answered")
		}
	case "resolved":
		return model.Ask{}, "", false, Errorf(apicode.AskResolved, "ask is already resolved")
	default:
		return model.Ask{}, "", false, Errorf(apicode.AskStateInvalid, "ask has an invalid state")
	}
	applied, err := transition.Apply(ctx, tx, ledger, ask, held)
	return applied, scope, blockHeld, err
}

func readTransitionAsk(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string) (model.Ask, *AskDocument, string, bool, error) {
	canonical := id
	if parsed, err := uuid.Parse(id); err == nil {
		canonical = parsed.String()
	}
	var ask model.Ask
	var scope, blockIssue, blockName *string
	var block, approval AskDocument
	var blockProject string
	var now time.Time
	var blockHeld bool
	opened := make(map[string]int64, 1)
	b := &pgx.Batch{}
	b.Queue(AskForTransitionSelect+`, now(), ba.issue_key, coalesce(ba.project_key, ''), ba.name, `+refs.AskBlockHeldSQL("a")+AskForTransitionFrom, id).QueryRow(func(row pgx.Row) error {
		var err error
		ask, err = ScanAskRow(row, append(AskDocumentTargets(&block, &approval), &scope, &now, &blockIssue, &blockProject, &blockName, &blockHeld)...)
		return err
	})
	events.QueueOpenedEventIDs(ctx, b, []string{canonical}, opened)
	if err := ledger.Asks.QueueReads(b, canonical); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	if err := applyOpenedEventIDs([]*model.Ask{&ask}, opened); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	ledger.SeedNow(now)
	if ask.BlockArtifact != nil && blockName != nil {
		ledger.RegisterArtifactOwner(ask.BlockArtifact.ID, docs.ArtifactOwnerRow{
			IssueKey: blockIssue, Project: blockProject, Slug: ask.BlockArtifact.Slug, Name: *blockName,
			Primary: ask.BlockArtifact.Primary,
		})
	}
	return ask, DocumentOfAsk(ask, &block, &approval), Deref(scope), blockHeld, nil
}

func selectedOptions(options []model.AskOption, selected []string) bool {
	labels := make(map[string]struct{}, len(options))
	for _, option := range options {
		labels[option.Label] = struct{}{}
	}
	seen := make(map[string]struct{}, len(selected))
	for _, value := range selected {
		if _, exists := labels[value]; !exists {
			return false
		}
		if _, duplicate := seen[value]; duplicate {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}
