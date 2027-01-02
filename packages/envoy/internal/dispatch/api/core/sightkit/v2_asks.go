package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func IssueNotFoundV2(key string) error {
	return wirekit.Errorf(apicode.IssueNotFound, "no issue %s", key)
}
