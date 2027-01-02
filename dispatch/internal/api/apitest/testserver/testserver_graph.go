//go:build testhooks

package testserver

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func graphTestInput(options GraphTestOptions) graph.GraphDepsInput {
	questionMapKeys := options.QuestionMapETagKeys
	if questionMapKeys == nil {
		questionMapKeys = apitest.TestSigningKey.Derive(graph.QuestionMapETagKeyInfo)
	}
	return graph.GraphDepsInput{QuestionMapETagKeys: questionMapKeys}
}

func graphTestServed(options GraphTestOptions, served *api.ServerForTest) {
	(*api.ServerReferencesBoundForTest(served)) = cmp.Or(options.ReferencesBound, apitest.TestReferencesClosureBound)
	served.Hooks.AfterReferencesViewer = options.AfterReferencesViewer
}

func graphTestQuestionMaps(options GraphTestOptions, served *api.ServerForTest, logs *slog.Logger) {
	if options.QuestionBlocksCache != nil {
		(*api.ServerQuestionBlocksCacheForTest(served)) = options.QuestionBlocksCache
	}
	(*api.ServerQuestionMapHooksForTest(served)) = options.QuestionMapHooks
	(*api.ServerGraphExcerptLogsForTest(served)) = cmp.Or(options.GraphExcerptLogs, logs)
}

type GraphTestOptions struct {
	ReferencesBound       time.Duration
	QuestionMapETagKeys   [][]byte
	QuestionBlocksCache   *refs.QuestionBlocksCache
	QuestionMapHooks      *refs.QuestionHooks
	AfterReferencesViewer func()
	GraphExcerptLogs      *slog.Logger
}
