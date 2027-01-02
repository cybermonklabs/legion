package statekit

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type ServerQuestionsState struct {
	QuestionMapSeal     wirekit.QuestionMapETagSeal `json:"-" dispatch:"private"`
	QuestionBlocksCache *refs.QuestionBlocksCache   `json:"-" dispatch:"private"`
	OwedVersionTexts    refs.VersionTexts           `json:"-" dispatch:"private"`
	QuestionMapHooks    *refs.QuestionHooks         `json:"-" dispatch:"private"`
	GraphExcerptLogs    *slog.Logger                `json:"-" dispatch:"private"`
	ReferencesBound     time.Duration               `json:"-" dispatch:"private"`
}
