package core

import (
	"context"
	"encoding/base64"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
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

// Preflight checks the ask's current owner, anchor and planned uploads without calling the writer.
func (k AskKit) Preflight(ctx context.Context, ask asking.NewAsk, actor model.Actor, pictures []askroutes.AskPictureInput, uploads []askroutes.AskPictureUpload) error {
	pool, err := k.ReadyPool()
	if err != nil {
		return err
	}
	owner := OwnerOf(ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err := OpenOwnerRefusal(ctx, pool, owner, RefusedWhenClosed); err != nil {
		return err
	}
	if ask.Quote != nil {
		if err := k.preflightAskAnchor(ctx, pool, owner, ask.Quote, actor); err != nil {
			return err
		}
	}
	if err := k.askPeopleRefusal(ctx, pool, owner, ask.Question); err != nil {
		return err
	}
	if uploads == nil {
		return nil
	}
	if len(uploads) != len(pictures) {
		return InputErrorf("uploads", apicode.InvalidAsk, "uploads must have one entry for each picture")
	}
	if len(uploads) == 0 {
		return nil
	}
	target := ArtifactTarget{IssueKey: owner.IssueKey}
	if target.IssueKey == nil {
		target.Project, err = k.AskReads().In(pool).OwnerProject(ctx, owner.IssueKey, owner.ArtifactID)
		if err != nil {
			return err
		}
	}
	return k.preflightAskUploads(ctx, pool, target, pictures, uploads)
}

func (s *Server) preflightAskUploads(ctx context.Context, q Queryer, target ArtifactTarget, pictures []askroutes.AskPictureInput, uploads []askroutes.AskPictureUpload) error {
	planned := make(plannedArtifacts, len(uploads))
	for index, upload := range uploads {
		picture := pictures[index]
		header, err := base64.StdEncoding.DecodeString(upload.Header)
		if err != nil {
			return InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must be base64-encoded")
		}
		if upload.Size < 0 || len(header) > min(upload.Size, 512) {
			return InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must fit within the file and use at most 512 bytes")
		}
		input, err := formUploadInput(JsonArtifactUpload{Name: picture.Name}, &UploadFile{ContentType: upload.MIME, Content: header})
		if err != nil {
			return err
		}
		kind, _, err := uploadKindOf(input, target, upload.Size)
		if err != nil {
			return err
		}
		if kind != "image" {
			return InputErrorf("uploads", apicode.InvalidArtifact, "%q must upload as a PNG, JPEG, GIF or WebP image", picture.Name)
		}
		destination, err := s.fileUploadDestination(ctx, q, target, input, kind, planned)
		if err != nil {
			return err
		}
		artifact := destination.uploaded(target, kind)
		if destination.created {
			artifact.Name = input.name
		}
		number := destination.standing().Number + 1
		if err := pictureUploadRefusal(target, artifact.Slug, number, picture.Ref); err != nil {
			return err
		}
		artifact.Versions = []model.Version{{Number: number}}
		planned[artifact.Slug] = artifact
	}
	return nil
}
