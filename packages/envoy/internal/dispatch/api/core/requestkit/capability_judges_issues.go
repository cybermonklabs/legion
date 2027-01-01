package requestkit

import (
	"context"

	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// sentBesideLinks is the room the check keeps for what an edit's call sends and its request leaves
// out: the command's session, and a text the caller has yet to write.
const sentBesideLinks = 64 << 10

const heldLinksBytes = `
	select coalesce(sum(octet_length(to_jsonb(url)::text) + octet_length(to_jsonb(kind)::text) + octet_length('{"url":,"kind":},')), 0)
	from issue_external_links where issue_key = $1`

// The command sends the links it adds beside those the issue holds (sendLinks).
func (s *Server) LinksPastTheBound(ctx context.Context, q core.Queryer, key string, step core.RuleStep) (*core.RuleAtCall, error) {
	var held int64
	if err := q.QueryRow(ctx, heldLinksBytes, key).Scan(&held); err != nil {
		return nil, fmt.Errorf("add up the links of issue %s: %w", key, err)
	}
	limit, tooLarge := s.bodyBoundOf(step.Route)
	if int64(len(step.Body))+held+sentBesideLinks <= limit {
		return nil, nil
	}
	return core.RuleAtCallOf(tooLarge.Code, fmt.Sprintf("the command sends these links beside the ones the issue holds, and the call's body may pass its bound of %d bytes", limit)), nil
}

func StatusChangeSettlesAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.IssueChanged, "a status change to done saves the pending document edits of each issue it closes before its first step "+
		"checks expected_sequence, and a saved edit of the named issue moves its sequence")
}
