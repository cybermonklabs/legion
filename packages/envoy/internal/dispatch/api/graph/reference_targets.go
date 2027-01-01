package graph

import (
	"crypto/sha256"
	"encoding/hex"

	"fmt"
	"io"

	"net/http"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) getReferenceTargets(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	targets, err := graphkit.Of(s.Server).ReferenceTargets(r.Context(), actor, actor.Reader(), r.URL.Query()["ref"], trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	etag := referenceTargetsETag(targets)
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, displaymodel.ReferenceTargets{Targets: targets})
}

func referenceTargetsETag(targets []displaymodel.ReferenceTarget) string {
	hash := sha256.New()
	hashReferenceTargets(hash, targets)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func hashReferenceTargets(hash io.Writer, targets []displaymodel.ReferenceTarget) {
	for _, target := range targets {
		_, _ = fmt.Fprintf(hash, "%s %s %t %t %t %s %s %s %s %d %s %d %s %d %s %d %s %d %s %d %s\n", target.Ref, target.Kind, target.Gone,
			target.IndexOwed, target.Ambiguous, etagTime(target.EditedAt), etagTime(target.DeletedAt), etagActor(target.DeletedBy),
			etagActor(target.Author), len(target.AskPart), target.AskPart, len(target.DocumentName), target.DocumentName,
			len(target.Name), target.Name, len(target.Status), target.Status, len(target.TextTree), target.TextTree,
			len(target.NameTree), target.NameTree)
		if target.Pin != nil {
			_, _ = fmt.Fprintf(hash, "pin %d %s %d %s\n", len(target.Pin.Text), target.Pin.Text, len(target.Pin.TextTree), target.Pin.TextTree)
		}
	}
}

func etagTime(at *time.Time) string {
	if at == nil {
		return "-"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func etagActor(actor *model.Actor) string {
	if actor == nil {
		return "-"
	}
	return actor.Kind + "/" + actor.ID
}
