package documents

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = apiasks.DeclarePicturePlanner(func(s *core.Server, ctx context.Context, q core.Queryer, owner core.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	return Of(s).planAskPictures(ctx, q, owner, uploads)
})

// planAskPictures gives each image upload on owner, in order, the picture its upload would store:
// the address that the upload would get once the uploads before it are stored (as
// FileUploadDestination assigns it, and NextArtifactSlug against every stored reference key),
// captioned by its file name. An upload that the upload route would refuse is refused as that route
// refuses it.
func (s *Server) planAskPictures(ctx context.Context, q core.Queryer, owner core.Owner, uploads []askroutes.AskPictureUpload) ([]askroutes.AskPictureInput, error) {
	target := core.ArtifactTarget{IssueKey: owner.IssueKey}
	if target.IssueKey == nil {
		project, err := s.AskReads().In(q).OwnerProject(ctx, owner.IssueKey, owner.ArtifactID)
		if err != nil {
			return nil, err
		}
		target.Project = project
	}
	planned := make(documentkit.PlannedArtifacts, len(uploads))
	pictures := make([]askroutes.AskPictureInput, len(uploads))
	for index, upload := range uploads {
		header, err := base64.StdEncoding.DecodeString(upload.Header)
		if err != nil {
			return nil, core.InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must be base64-encoded")
		}
		if upload.Size < 0 || len(header) > min(upload.Size, 512) {
			return nil, core.InputErrorf("uploads", apicode.InvalidArtifact, "picture upload header must fit within the file and use at most 512 bytes")
		}
		input, err := FormUploadInput(documentkit.JsonArtifactUpload{Name: upload.Name}, &core.UploadFile{ContentType: upload.MIME, Content: header})
		if err != nil {
			return nil, err
		}
		kind, _, err := UploadKindOf(input, target, upload.Size)
		if err != nil {
			return nil, err
		}
		if kind != "image" {
			return nil, core.InputErrorf("uploads", apicode.InvalidArtifact, "%q must upload as a PNG, JPEG, GIF or WebP image", upload.Name)
		}
		destination, err := s.FileUploadDestination(ctx, q, target, input, kind, planned)
		if err != nil {
			return nil, err
		}
		artifact := destination.Uploaded(target, kind)
		if destination.Created {
			artifact.Name = input.Name
		}
		number, err := plannedVersionNumber(ctx, q, destination, kind)
		if err != nil {
			return nil, err
		}
		artifact.Versions = []model.Version{{Number: number}}
		planned[artifact.Slug] = artifact
		pictures[index] = askroutes.AskPictureInput{
			Name: upload.Name,
			Ref:  fmt.Sprintf("dispatch://%s/artifact/%s@v%d", target.RefPrefix(), artifact.Slug, number),
		}
	}
	return pictures, nil
}

// plannedVersionNumber is the number of the version that the upload to destination stores: one past
// the newest version of its artifact. A planned artifact holds the one version its planned upload
// stores; the newest version of a stored artifact is read, as the upload reads it.
func plannedVersionNumber(ctx context.Context, q core.Queryer, destination documentkit.UploadDestination, kind string) (int, error) {
	if count := len(destination.Artifact.Versions); count > 0 {
		return destination.Artifact.Versions[count-1].Number + 1, nil
	}
	if destination.Created {
		return 1, nil
	}
	standing, err := newestFileVersion(ctx, q, kind, destination.Artifact.ID)
	if err != nil {
		return 0, err
	}
	return standing.Number + 1, nil
}

func (s *Server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	first := &pgx.Batch{}
	id, err := QueueDocumentAskOwner(first, r)
	if err == nil {
		err = s.Deps.Store.Pool.SendBatchInOneTrip(r.Context(), first).Close()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	apiasks.Of(s.Server).AskRoutes().ListOfOwner(w, r, conversationkit.Of(s.Server).AskOwner(core.DocumentOwner(id)))
}

func (s *Server) listDocumentAsksV2(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	id, err := core.ParseArtifactID(r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	owner := conversationkit.Of(s.Server).AskOwner(core.DocumentOwner(id))
	owner.Held = func(b *pgx.Batch) error {
		_, err := QueueDocumentAskOwner(b, r)
		return err
	}
	apiasks.Of(s.Server).AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}
