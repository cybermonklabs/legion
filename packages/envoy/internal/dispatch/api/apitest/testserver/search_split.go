//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

var SearchKeywordLegsSQL = api.SearchKeywordLegsForTest(api.SearchKeywordRankForTest)
