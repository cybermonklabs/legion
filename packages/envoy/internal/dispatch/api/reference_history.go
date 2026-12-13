package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// referenceHistoryDescription is shared by the two declarations of the target read.
const referenceHistoryDescription = " Dispatch-Reference-History: 1 opts into authorized document-block history: " +
	"a gone, unambiguous document-block member carries last_held only when the caller may read its owning " +
	"document and version and may see that block, including a block reserved for its author. The link is the " +
	"canonical dispatch:// block address pinned to the newest indexed version below its removal that held " +
	"the block; versions with no block index are skipped. No readable indexed history or no permission leaves " +
	"the key absent, with no name, text, tree or identity. Current members and blocks of posts carry no " +
	"last_held. Without that exact header the response bytes and ETag are unchanged and no history is read. " +
	"The ETag also binds the opt-in, its reader and every authorized last_held; Vary names " +
	"Dispatch-Reference-History on both 200 and 304, and Cookie and Authorization for opted-in responses. " +
	"GET /api/v1/references and GET /api/v2/references with the same opt-in open an unpinned deleted " +
	"document-block address at that last indexed version; an explicit @vN still opens the version it names."

// referenceHistoryVariant keeps the opt-in on 200 and 304 answers, even where no history is
// available. An opted-in answer also varies by the credential that authorizes its history.
func referenceHistoryVariant(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", referenceHistoryHeader)
	history := wantsReferenceHistory(r)
	if history {
		w.Header().Add("Vary", "Cookie")
		w.Header().Add("Vary", "Authorization")
	}
	return history
}

// credentialedReferenceReader keeps the identity selected for graph visibility while restoring
// the request credential that Recorded drops. History also checks project access, which refuses
// an unresolved actor; replacing who with the caller would discard the selected read-as identity.
func credentialedReferenceReader(ctx context.Context, who model.Actor) model.Actor {
	who.Credential = resolvedCredential(ctx)
	return who
}

// Only the document block index records the version relation this reader can authorize.
// Native node-tree owners have no RN3 binding here; their versions cannot be inferred from
// document versions.
func (s *server) documentBlockHistory(ctx context.Context, who model.Actor, ref text.Ref) (model.GraphNode, int, error) {
	if ref.Kind != "block" || ref.Item != "" {
		return model.GraphNode{}, 0, nil
	}
	ref.Pin = 0
	// Lens findings have their own block kind and no document version history.
	target, ok := refs.TargetOf(ref)
	if !ok || target.Kind != refs.BlockNodeKind {
		return model.GraphNode{}, 0, nil
	}
	documentKey, _, _ := strings.Cut(target.ID, "#")
	document, found, err := documentAtAddress(ctx, s.deps.Store.Pool, who, documentKey)
	if err != nil || !found {
		return model.GraphNode{}, 0, err
	}
	version, err := refs.LastHeldBlockVersion(ctx, s.deps.Store.Pool, credentialedReferenceReader(ctx, who), document.ID, target.ID, ref.Block)
	return document, version, err
}

// referenceTargetHistory fills only the link of a gone, unambiguous document block. In
// particular, it never restores a gone target's name, text, tree, author or other identity.
func (s *server) referenceTargetHistory(ctx context.Context, who model.Actor, parsed []text.Ref, answers []displaymodel.ReferenceTarget) error {
	for index := range answers {
		answer := &answers[index]
		if !answer.Gone || answer.Ambiguous || parsed[index].Kind != "block" || parsed[index].Item != "" {
			continue
		}
		document, version, err := s.documentBlockHistory(ctx, who, parsed[index])
		if err != nil {
			return err
		}
		if version != 0 {
			answer.LastHeld = refs.BlockRef(document.Ref, parsed[index].Block) + "@v" + strconv.Itoa(version)
		}
	}
	return nil
}

// hashReferenceHistory leaves the deployed default tag unchanged. Opted-in tags bind the
// variant, the reader and each authorized link, including an answer with no available history.
func hashReferenceHistory(hash io.Writer, targets []displaymodel.ReferenceTarget, history bool, who model.Actor) {
	if !history {
		return
	}
	_, _ = fmt.Fprintf(hash, "history=1\nreader=%s %s %v\n", who.Kind, who.ID, refs.VisibilityArg(who))
	for _, target := range targets {
		_, _ = fmt.Fprintf(hash, "%d %s\n", len(target.LastHeld), target.LastHeld)
	}
}
