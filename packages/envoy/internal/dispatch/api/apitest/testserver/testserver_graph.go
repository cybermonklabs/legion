//go:build testhooks

package testserver

import (
	"cmp"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func graphTestInput(options apitest.GraphTestOptions) api.GraphDepsInput {
	questionMapKeys := options.QuestionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = apitest.TestSigningKey.Derive(api.QuestionMapETagKeyInfo)
	}
	return api.GraphDepsInput{QuestionMapETagKeys: questionMapKeys}
}

func graphTestServed(options apitest.GraphTestOptions, served *api.ServerForTest) {
	(*api.ServerReferencesBoundForTest(served)) = cmp.Or(options.ReferencesBound, apitest.TestReferencesClosureBound)
}

func graphTestQuestionMaps(options apitest.GraphTestOptions, served *api.ServerForTest, logs *slog.Logger) {
	if options.QuestionBlocksCache != nil {
		(*api.ServerQuestionBlocksCacheForTest(served)) = options.QuestionBlocksCache
	}
	(*api.ServerQuestionMapHooksForTest(served)) = options.QuestionMapHooks
	(*api.ServerGraphExcerptLogsForTest(served)) = cmp.Or(options.GraphExcerptLogs, logs)
}
