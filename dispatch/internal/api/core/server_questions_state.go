package core

import (
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

type ServerQuestionsState struct {
	QuestionMapSeal     QuestionMapETagSeal       `json:"-" dispatch:"private"`
	QuestionBlocksCache *refs.QuestionBlocksCache `json:"-" dispatch:"private"`
	OwedVersionTexts    refs.VersionTexts         `json:"-" dispatch:"private"`
	QuestionMapHooks    *refs.QuestionHooks       `json:"-" dispatch:"private"`
	GraphExcerptLogs    *slog.Logger              `json:"-" dispatch:"private"`
	ReferencesBound     time.Duration             `json:"-" dispatch:"private"`
}
