//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	"mime/multipart"
	"net/http"
	apihttp "net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apicore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ServerBeforeTreeStoreForTest(v *server) *func() { return &v.Hooks.BeforeTreeStore }

var ServerCommentEventPayloadForTest = func(s *server, ctx context.Context, q core.Queryer, ledger *docs.Ledger, comment *model.Comment, artifactName string, thread conversationkit.CommentEventThread, changes model.ReferenceChanges) (model.CommentEventPayload, error) {
	return conversationkit.Of(s.Server).CommentEventPayload(ctx, q, ledger, comment, artifactName, thread, changes)
}

var ServerDocumentSocketStillResolvesForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillResolves(arg0)
}

var ServerDrainBeforeAnswerForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return requestkit.Of(s.Server).DrainBeforeAnswer(route, handler)
}

var ServerFindArtifactByNameOrSlugForTest = func(s *server, ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (model.Artifact, error) {
	return documentkit.Of(s.Server).FindArtifactByNameOrSlug(ctx, q, target, name)
}

var ServerLimitedTokenMessagesForTest = (*server).LimitedTokenMessages

var ServerLoadAnchorArtifactForTest = func(s *server, ctx context.Context, q core.Queryer, owner core.Owner, artifactRef string) (model.Artifact, error) {
	return conversationkit.Of(s.Server).LoadAnchorArtifact(ctx, q, owner, artifactRef)
}

var ServerLoadArtifactAtSlugForTest = func(s *server, ctx context.Context, q core.Queryer, target core.ArtifactTarget, slug string) (model.Artifact, error) {
	return documentkit.Of(s.Server).LoadArtifactAtSlug(ctx, q, target, slug)
}

var ServerMultipartArtifactUploadForTest = func(s *server, r *http.Request) (documentkit.ArtifactUploadInput, multipart.File, bool, error) {
	return documentkit.Of(s.Server).MultipartArtifactUpload(r)
}

var ServerReadForForTest = func(s *server, w apihttp.ResponseWriter) func() { return requestkit.Of(s.Server).ReadFor(w) }

var ServerReadHeldRequestKeyForTest = func(s *server, ctx apicontext.Context, login string, key string) (apicore.HeldRequestKey, bool, error) {
	return usecases.Of(s.Server).ReadHeldRequestKey(ctx, login, key)
}

var ServerResolveSuggestionProjectForTest = func(s *server, ctx context.Context, source searchkit.SuggestionSource) (string, error) {
	return searchkit.Of(s.Server).ResolveSuggestionProject(ctx, source)
}

var ServerStoreBodyDisplayTreesForTest = func(s *server, ctx context.Context, subject string, bodies ...string) {
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, subject, bodies...)
}

var ServerStoreEventDisplayTreesForTest = (*server).StoreEventDisplayTrees

var ServerVerificationDocumentOfReadForTest = func(s *server, ctx context.Context, issueKey string) (model.Artifact, bool, core.RepositoryAnswer, error) {
	return checkkit.Of(s.Server).VerificationDocumentOfRead(ctx, issueKey)
}
