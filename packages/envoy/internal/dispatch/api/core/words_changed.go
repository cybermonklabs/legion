package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

var WordsChangedRefusal = apicode.Refusal{Condition: apicode.WordsRevisionMoved, Code: apicode.NodeChanged}

//go:fix inline
type WordsChangedBody = refusalform.WordsChangedBody
