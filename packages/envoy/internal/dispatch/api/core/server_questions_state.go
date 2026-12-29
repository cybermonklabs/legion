package core

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type ServerQuestionsState struct {
	QuestionMapSeal        QuestionMapETagSeal
	QuestionBlocksCache    *refs.QuestionBlocksCache
	OwedVersionTexts       refs.VersionTexts
	QuestionMapHooks       *questionMapReadHooks
	GraphExcerptLogs       *slog.Logger
	ReferencesBound        time.Duration
	BetweenPersonPageReads func()
}
