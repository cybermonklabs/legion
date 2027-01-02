package asks

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func askPeopleRefusal(ctx context.Context, q core.Queryer, s *core.Server, owner core.Owner, question string) error {
	_, err := core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID},
		threads.PeopleIn(question, s.Deps.Origins), nil)
	return err
}

// PicturePlanner gives each image upload that an ask dry run plans on owner, in order, the picture
// its upload would store, or the refusal the upload would meet.
type PicturePlanner func(s *core.Server, ctx context.Context, q core.Queryer, owner core.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error)

// planPictures is the planner that package documents declares: it holds the rules of an upload and
// imports this package.
var planPictures PicturePlanner

// DeclarePicturePlanner gives the ask dry runs the planner of their image uploads.
func DeclarePicturePlanner(plan PicturePlanner) bool {
	planPictures = plan
	return true
}

// PlanPictures gives each image upload that a dry run plans on owner the picture its upload would
// store, without calling the writer.
func (k AskKit) PlanPictures(ctx context.Context, owner asking.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	pool, err := k.ReadyPool()
	if err != nil {
		return nil, err
	}
	return k.planAskPictures(ctx, pool, core.OwnerOf(owner.IssueKey, owner.ArtifactID), uploads)
}

func (k AskKit) planAskPictures(ctx context.Context, q core.Queryer, owner core.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	if len(uploads) == 0 {
		return nil, nil
	}
	if planPictures == nil {
		return nil, errors.New("dispatch: no planner of picture uploads is declared")
	}
	return planPictures(k.Server, ctx, q, owner, uploads)
}

// PreflightOpen checks the ask's current owner, the place under, after and responds_to name in its
// issue's conversation tree, the person it would wait on, its anchor and the people it names, in the
// order opening reads them, without calling the writer.
func (k AskKit) PreflightOpen(ctx context.Context, ask asking.NewAsk, actor model.Actor) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	owner := core.OwnerOf(ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err := core.OpenOwnerRefusal(ctx, pool, owner, core.RefusedWhenClosed); err != nil {
		return err
	}
	var under *asks.Under
	if ask.Under != nil && ask.Owner.IssueKey != nil {
		if under, err = conversationkit.PlaceAskUnder(ctx, pool, *ask.Owner.IssueKey, *ask.Under, uuid.NewString(), k.Clock().Now()); err != nil {
			return err
		}
	}
	opening := asks.New{IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, Author: actor, AskedOf: ask.AskedOf, Under: under}
	if err := asks.RefuseUnreadOpening(ctx, pool, opening); err != nil {
		return err
	}
	if ask.Quote != nil {
		if err := conversationkit.Of(k.Server).PreflightAskAnchor(ctx, pool, owner, ask.Quote, actor); err != nil {
			return err
		}
	}
	return askPeopleRefusal(ctx, pool, k.Server, owner, ask.Question)
}

// PreflightReword checks an edit of the stored ask's words, and the image uploads it plans, as the
// write would (judgeAskReword reads the same), without calling the writer. The ask's own rules come
// before the uploads, and the wording rules after them, over the pictures the uploads add.
func (k AskKit) PreflightReword(ctx context.Context, id string, input askroutes.EditAskInput, editor asking.Editor, uploads []askroutes.AskPictureUpload) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	stored, owner, err := k.preflightStoredAsk(ctx, pool, id)
	if err != nil {
		return err
	}
	uses := conversationkit.Of(k.Server).AskUses()
	if err := uses.Server.RefuseDeleted(stored.Document); err != nil {
		return err
	}
	edit, err := askroutes.EditOf(input)
	if err != nil {
		return err
	}
	if len(uploads) > 0 {
		if err := asking.RefuseEdit(stored.Ask, edit, editor); err != nil {
			return err
		}
		uploaded, err := k.planAskPictures(ctx, pool, owner, uploads)
		if err != nil {
			return err
		}
		var given []askroutes.AskPictureInput
		if input.Pictures != nil {
			given = *input.Pictures
		}
		pictures := append(slices.Clone(given), uploaded...)
		input.Pictures = &pictures
		if edit, err = askroutes.EditOf(input); err != nil {
			return err
		}
	}
	return uses.RefuseRewording(ctx, pool, stored.Ask, edit, editor)
}

// PreflightHandOn checks that the stored ask may be handed to the person login, as handing it on
// would, without calling the writer.
func (k AskKit) PreflightHandOn(ctx context.Context, id, login string) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	stored, _, err := k.preflightStoredAsk(ctx, pool, id)
	if err != nil {
		return err
	}
	if err := asking.RefuseHandingOn(stored.Ask); err != nil {
		return err
	}
	return asks.RefuseUnreadHandOn(ctx, pool, stored.Ask, login)
}

// preflightStoredAsk reads the ask that a dry run edits, and refuses it where its owner is not open.
func (k AskKit) preflightStoredAsk(ctx context.Context, q core.Queryer, id string) (asks.Stored, core.Owner, error) {
	stored, err := asks.StoredUnchecked(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = askroutes.NoAsk(id)
	}
	if err != nil {
		return asks.Stored{}, core.Owner{}, err
	}
	owner := core.OwnerOf(stored.Ask.IssueKey, stored.Ask.ArtifactID)
	return stored, owner, core.OpenOwnerRefusal(ctx, q, owner, core.RefusedWhenClosed)
}
