package conversations

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type LayerJudgement struct {
	Refusal         error            `json:"-" dispatch:"private"`
	InputRefusal    error            `json:"-" dispatch:"private"`
	Unreadable      bool             `json:"-" dispatch:"private"`
	UnreadInHandler bool             `json:"-" dispatch:"private"`
	AtCall          *core.RuleAtCall `json:"-" dispatch:"private"`
	Marked          context.Context  `json:"-" dispatch:"private"`
}
