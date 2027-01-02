package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
)

func IssueNotFoundV2(key string) error {
	return wirekit.Errorf(apicode.IssueNotFound, "no issue %s", key)
}
