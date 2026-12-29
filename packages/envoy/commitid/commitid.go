package commitid

import (
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const Words = contracts.CommitIDRule

var pattern = regexp.MustCompile(contracts.CommitIDPattern)

func Valid(id string) bool {
	return pattern.MatchString(id)
}

func Zero(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}
