//go:build testhooks

package apitest

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type GraphTestOptions struct {
	ReferencesBound     time.Duration
	QuestionMapETagKeys [][]byte
	QuestionBlocksCache *refs.QuestionBlocksCache
	QuestionMapHooks    *refs.QuestionHooks
	GraphExcerptLogs    *slog.Logger
}
