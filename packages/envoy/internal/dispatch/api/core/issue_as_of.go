package core

import (
	"context"
	"fmt"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// refuseParameterAtCut answers 400 AS_OF_NOT_SERVED, naming parameter, for a request at a cut
func RefuseParameterAtCut(w http.ResponseWriter, r *http.Request, parameter, reason string) bool {
	if _, atCut := asof.CutFrom(r.Context()); !atCut || !r.URL.Query().Has(parameter) {
		return false
	}
	WriteError(w, r, apicode.AsOfNotServed, parameter+": "+reason+"; send the request with no "+parameter)
	return true
}

// refuseThreadPageAtCut refuses a page of threads at a cut (refuseParameterAtCut): order names
func RefuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return RefuseParameterAtCut(w, r, "order",
		"a page of threads is answered at the present only, so a list at a past time answers no page")
}

func (s *Server) AskFieldsAtTheCut(ctx context.Context, asks []model.Ask, at func(index int) string, trees bool) (map[string]bool, error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(asks) == 0 {
		return nil, nil
	}
	if err := s.leaveOutPastWaitingOn(ctx, asks, at); err != nil {
		return nil, err
	}
	ids := make([]string, len(asks))
	var unpinned []string
	for index := range asks {
		ids[index] = asks[index].ID
		if anchorNamesNoBlock(asks[index].Anchor) {
			unpinned = append(unpinned, asks[index].ID)
		}
	}
	wordingUnknown, err := s.IdsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, ids, cut)
	if err != nil {
		return nil, fmt.Errorf("read which asks have no wording at the cut: %w", err)
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		if undatedBlocks, err = s.IdsReadAtTheCut(ctx, asof.AskAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which asks' anchor blocks no record gives at the cut: %w", err)
		}
	}
	for index := range asks {
		ask := &asks[index]
		applyAskFieldsAtTheCut(ctx, ask, at(index), trees, wordingUnknown[ask.ID], undatedBlocks[ask.ID])
	}
	return undatedBlocks, nil
}

func applyAskFieldsAtTheCut(ctx context.Context, ask *model.Ask, place string, trees, wordingUnknown, undatedBlock bool) {
	LeaveOut(ctx, place+"/"+model.ReferencedByCountKey, place+"/rewrite")
	leaveOutAskParts(ctx, place, len(ask.Options), ask.Answer != nil)
	if wordingUnknown {
		leaveOutAskWording(ctx, place, trees)
	}
	if ask.WaitingOnPerson == "" {
		LeaveOut(ctx, place+"/waiting_on_person")
	}
	if ask.Approval != nil && len(ask.Approval.Documents) == 0 {
		LeaveOut(ctx, place+"/approval/documents")
	}
	if undatedBlock {
		LeaveOut(ctx, place+"/anchor/block_id")
	}
}
