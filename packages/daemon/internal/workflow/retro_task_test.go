package workflow

import (
	"regexp"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
)

var stepsSentence = regexp.MustCompile(" " + regexp.QuoteMeta(stepsLabel) + `: [^.]*\.`)

func architectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + treeRoleToken(t, issue, claim.RoleArchitect)
}
