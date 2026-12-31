package core

import (
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type ReferenceReadHooks struct {
	AfterViewer func() `json:"-" dispatch:"private"`
}

type ServerQuestionsState struct {
	QuestionMapSeal        QuestionMapETagSeal       `json:"-" dispatch:"private"`
	QuestionBlocksCache    *refs.QuestionBlocksCache `json:"-" dispatch:"private"`
	OwedVersionTexts       refs.VersionTexts         `json:"-" dispatch:"private"`
	QuestionMapHooks       *refs.QuestionHooks       `json:"-" dispatch:"private"`
	ReferenceReadHooks     *ReferenceReadHooks       `json:"-" dispatch:"private"`
	GraphExcerptLogs       *slog.Logger              `json:"-" dispatch:"private"`
	ReferencesBound        time.Duration             `json:"-" dispatch:"private"`
	BetweenPersonPageReads func()                    `json:"-" dispatch:"private"`
}
