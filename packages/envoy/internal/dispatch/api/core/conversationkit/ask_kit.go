package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) AskOwner(owner core.Owner) askroutes.Owner {
	asked := askroutes.Owner{Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}}
	if key := owner.IssueKey; key != nil {
		asked.Missing = func(ctx context.Context) error { return s.RefuseMissingIssueOnPool(ctx, *key) }
	}
	return asked
}
