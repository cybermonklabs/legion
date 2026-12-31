package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectAdmissionLinks(ctx context.Context, q store.Queryer, reply []byte) ([]byte, error) {
	if !core.ViewerHidesRows(ctx) {
		return reply, nil
	}
	links := func(reply []byte, hides func(string) bool) ([]byte, error) {
		sight := core.KeptIssueSight{Hides: hides}
		reply, err := core.ReplaceMember(reply, "blocked_by", sight.Keys)
		if err != nil {
			return nil, err
		}
		return core.ReplaceMember(reply, "needs", sight.Keys)
	}
	var keys []string
	if _, err := links(reply, func(key string) bool { keys = append(keys, key); return false }); err != nil {
		return nil, err
	}
	hidden, err := core.HiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return reply, err
	}
	return links(reply, func(key string) bool { return hidden[key] })
}
