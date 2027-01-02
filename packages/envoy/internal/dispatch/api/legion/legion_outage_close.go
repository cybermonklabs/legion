package legion

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func (s *Server) outageEnd(ctx context.Context, write outageWrite) (core.LegionOutageRecord, error) {
	project, input := write.project, write.input
	issue, _, found, err := core.ReadOutageItem(ctx, s.Deps.Store.Pool, project, input.Item)
	if err != nil {
		return core.LegionOutageRecord{}, err
	}
	if !found || issue == "" {
		return core.LegionOutageRecord{}, core.Errorf(apicode.OutageNotReady, "outage item %d of %s has not opened yet; this end lands once its join has", input.Item, project)
	}
	status := "done"
	if _, err := issuekit.Of(s.Server).WriteIssue(ctx, core.IssueWriteCall{
		Writer: write.writer, Key: issue, Fields: core.UpdateIssueInput{Status: &status},
		Outliving: core.Outliving(ctx), AdviceRoute: core.RouteName(ctx),
		OutageEnd: &core.OutageEndWrite{Project: project, Issue: issue, Input: input, Recovery: write.recovery},
	}); err != nil {
		return core.LegionOutageRecord{}, err
	}
	return core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: true}, nil
}
