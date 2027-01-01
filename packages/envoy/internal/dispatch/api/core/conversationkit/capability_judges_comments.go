package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ProjectMarkAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func (s *Server) AnchorAtCall(ctx context.Context, q core.Queryer, owner core.Owner, anchor *model.AnchorInput, suggestion bool) (*core.RuleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor); err != nil {
		return nil, err
	}
	const markFound = "the anchor's mark is found in the live document, which only the call itself reads"
	switch {
	case anchor.Quote != nil:
		return core.RuleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	case suggestion:
		return core.RuleAtCallOf(apicode.AnchorMissing, markFound), nil
	}
	return core.RuleAtCallOf(apicode.AnchorMissing, markFound), nil
}
