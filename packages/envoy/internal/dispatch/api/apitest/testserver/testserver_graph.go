//go:build testhooks

package testserver

import (
	"cmp"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type GraphTestOptions struct {
	ReferencesBound     time.Duration
	ReferenceReadGate   func(http.Handler) http.Handler
	QuestionMapETagKeys [][]byte
	QuestionBlocksCache *refs.QuestionBlocksCache
	QuestionMapHooks    *core.QuestionMapReadHooksForTest
	GraphExcerptLogs    *slog.Logger
}

func graphTestInput(options GraphTestOptions) api.GraphDepsInput {
	questionMapKeys := options.QuestionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = apitest.TestSigningKey.Derive(api.QuestionMapETagKeyInfo)
	}
	return api.GraphDepsInput{QuestionMapETagKeys: questionMapKeys}
}

func graphTestServed(options GraphTestOptions, served *api.ServerForTest) {
	(*api.ServerReferencesBoundForTest(served)) = cmp.Or(options.ReferencesBound, apitest.TestReferencesClosureBound)
}

func graphTestQuestionMaps(options GraphTestOptions, served *api.ServerForTest, logs *slog.Logger) {
	if options.QuestionBlocksCache != nil {
		(*api.ServerQuestionBlocksCacheForTest(served)) = options.QuestionBlocksCache
	}
	(*api.ServerQuestionMapHooksForTest(served)) = options.QuestionMapHooks
	(*api.ServerGraphExcerptLogsForTest(served)) = cmp.Or(options.GraphExcerptLogs, logs)
}
