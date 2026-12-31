package core

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*Server).judgeAskCreate)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*Server).judgeAskCreate)
)

func (s *Server) judgeAskCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(askroutes.CreateAskInput)
	own := IssueOwner(step.Path.PathValue("key"))
	if step.Path.PathValue("key") == "" {
		_, document, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), ApiV2, RefusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	picturesPending := slices.ContainsFunc(step.StandIns, func(held StandIn) bool {
		return held.Pending.Input == "images"
	})
	ask, err := askroutes.NewAskOf(input, step.MemberSent("question"), picturesPending)
	if err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := AllowedProjectLogin(ctx, q, *input.AskedOf, func() (string, error) {
			return s.AskReads().In(q).OwnerProject(ctx, own.IssueKey, own.ArtifactID)
		}); err != nil {
			return nil, err
		}
	}
	under, err := askroutes.UnderOf(asking.Owner{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID}, input)
	if err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
	}
	if under != nil {
		under.Reader = caller.Reader(ctx)
		if _, err := placeAskUnder(ctx, q, *own.IssueKey, *under, uuid.NewString(), time.Now()); err != nil {
			return nil, err
		}
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, false)
	}
	return nil, s.askPeopleRefusal(ctx, q, own, ask.Question)
}

func (s *Server) askPeopleRefusal(ctx context.Context, q Queryer, owner Owner, question string) error {
	_, err := VisiblePersonMentions(ctx, q, threads.Write{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID},
		threads.PeopleIn(question, s.Deps.Origins), nil)
	return err
}

// PlanPictures gives each image upload that a preflight plans on owner the picture its upload would
// store, without calling the writer.
func (k AskKit) PlanPictures(ctx context.Context, owner asking.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	pool, err := k.ReadyPool()
	if err != nil {
		return nil, err
	}
	return k.planAskPictures(ctx, pool, OwnerOf(owner.IssueKey, owner.ArtifactID), uploads)
}

// PreflightOpen checks the ask's current owner, the place under, after and responds_to name in its
// issue's conversation tree, its anchor and the people it names, in the order opening reads them,
// without calling the writer.
func (k AskKit) PreflightOpen(ctx context.Context, ask asking.NewAsk, actor model.Actor) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	owner := OwnerOf(ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err := OpenOwnerRefusal(ctx, pool, owner, RefusedWhenClosed); err != nil {
		return err
	}
	if ask.Under != nil && ask.Owner.IssueKey != nil {
		if _, err := placeAskUnder(ctx, pool, *ask.Owner.IssueKey, *ask.Under, uuid.NewString(), k.Clock().Now()); err != nil {
			return err
		}
	}
	if ask.Quote != nil {
		if err := k.preflightAskAnchor(ctx, pool, owner, ask.Quote, actor); err != nil {
			return err
		}
	}
	return k.askPeopleRefusal(ctx, pool, owner, ask.Question)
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
	if err := k.AskUses().Server.RefuseDeleted(stored.Document); err != nil {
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
	return k.AskUses().RefuseRewording(ctx, pool, stored.Ask, edit, editor)
}

// PreflightHandOn checks that the stored ask may be handed to another person, without calling the
// writer.
func (k AskKit) PreflightHandOn(ctx context.Context, id string) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	stored, _, err := k.preflightStoredAsk(ctx, pool, id)
	if err != nil {
		return err
	}
	return asking.RefuseHandingOn(stored.Ask)
}

// preflightStoredAsk reads the ask that a preflight edits, and refuses it where its owner is not open.
func (k AskKit) preflightStoredAsk(ctx context.Context, q Queryer, id string) (asks.Stored, Owner, error) {
	stored, err := asks.StoredUnchecked(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = askroutes.NoAsk(id)
	}
	if err != nil {
		return asks.Stored{}, Owner{}, err
	}
	owner := OwnerOf(stored.Ask.IssueKey, stored.Ask.ArtifactID)
	return stored, owner, OpenOwnerRefusal(ctx, q, owner, RefusedWhenClosed)
}

// planAskPictures gives each image upload on owner, in order, the picture its upload would store:
// the address that the upload would get once the uploads before it are stored (as
// fileUploadDestination assigns it, and nextArtifactSlug against every stored reference key),
// captioned by its file name. An upload that the upload route would refuse is refused as that route
// refuses it.
func (s *Server) planAskPictures(ctx context.Context, q Queryer, owner Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	if len(uploads) == 0 {
		return nil, nil
	}
	target := ArtifactTarget{IssueKey: owner.IssueKey}
	if target.IssueKey == nil {
		project, err := s.AskReads().In(q).OwnerProject(ctx, owner.IssueKey, owner.ArtifactID)
		if err != nil {
			return nil, err
		}
		target.Project = project
	}
	planned := make(plannedArtifacts, len(uploads))
	pictures := make([]askroutes.AskPictureInput, len(uploads))
	for index, upload := range uploads {
		header, err := base64.StdEncoding.DecodeString(upload.Header)
		if err != nil {
			return nil, InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must be base64-encoded")
		}
		if upload.Size < 0 || len(header) > min(upload.Size, 512) {
			return nil, InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must fit within the file and use at most 512 bytes")
		}
		input, err := formUploadInput(JsonArtifactUpload{Name: upload.Name}, &UploadFile{ContentType: upload.MIME, Content: header})
		if err != nil {
			return nil, err
		}
		kind, _, err := uploadKindOf(input, target, upload.Size)
		if err != nil {
			return nil, err
		}
		if kind != "image" {
			return nil, InputErrorf("uploads", apicode.InvalidArtifact, "%q must upload as a PNG, JPEG, GIF or WebP image", upload.Name)
		}
		destination, err := s.fileUploadDestination(ctx, q, target, input, kind, planned)
		if err != nil {
			return nil, err
		}
		artifact := destination.uploaded(target, kind)
		if destination.created {
			artifact.Name = input.name
		}
		number := destination.standing().Number + 1
		artifact.Versions = []model.Version{{Number: number}}
		planned[artifact.Slug] = artifact
		pictures[index] = askroutes.AskPictureInput{
			Name: upload.Name,
			Ref:  fmt.Sprintf("dispatch://%s/artifact/%s@v%d", target.RefPrefix(), artifact.Slug, number),
		}
	}
	return pictures, nil
}
