package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ProjectMarkAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func (s *Server) AnchorAtCall(ctx context.Context, q core.Queryer, owner core.Owner, anchor *model.AnchorInput, kind docs.MarkKind) (*core.RuleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor, kind); err != nil {
		return nil, err
	}
	switch {
	case anchor.SourceSnapshot != nil:
		if _, err := core.QuoteSnapshotBytes(*anchor.SourceSnapshot); err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies the quoted source snapshot against the live document"), nil
	case anchor.BlockRange != nil:
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies and marks the exact range in the live document"), nil
	case anchor.Quote != nil:
		return core.RuleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	}
	return core.RuleAtCallOf(apicode.AnchorMissing,
		"the anchor's mark is found in the live document, which only the call itself reads"), nil
}
