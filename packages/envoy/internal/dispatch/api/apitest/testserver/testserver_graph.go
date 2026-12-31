//go:build testhooks

package testserver

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func graphTestInput(options GraphTestOptions) api.GraphDepsInput {
	questionMapKeys := options.QuestionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)
	}
	return api.GraphDepsInput{QuestionMapETagKeys: questionMapKeys}
}

func graphTestServed(options GraphTestOptions, served *api.ServerForTest) {
	(*api.ServerReferencesBoundForTest(served)) = cmp.Or(options.ReferencesBound, apitest.TestReferencesClosureBound)
	served.ReferenceReadHooks = options.ReferenceReadHooks
}

func graphTestQuestionMaps(options GraphTestOptions, served *api.ServerForTest, logs *slog.Logger) {
	if options.QuestionBlocksCache != nil {
		(*api.ServerQuestionBlocksCacheForTest(served)) = options.QuestionBlocksCache
	}
	(*api.ServerQuestionMapHooksForTest(served)) = options.QuestionMapHooks
	(*api.ServerGraphExcerptLogsForTest(served)) = cmp.Or(options.GraphExcerptLogs, logs)
}

type GraphTestOptions struct {
	ReferencesBound     time.Duration
	QuestionMapETagKeys [][]byte
	QuestionBlocksCache *refs.QuestionBlocksCache
	QuestionMapHooks    *refs.QuestionHooks
	ReferenceReadHooks  *core.ReferenceReadHooks
	GraphExcerptLogs    *slog.Logger
}
