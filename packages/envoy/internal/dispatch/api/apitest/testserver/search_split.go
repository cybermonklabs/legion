//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var SearchKeywordLegsSQL = core.SearchKeywordLegsForTest(core.SearchKeywordRankForTest)
