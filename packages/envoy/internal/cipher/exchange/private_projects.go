package exchange

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

type PrivateProjects struct {
	keys []string
}

func ParsePrivateProjects(setting string) (PrivateProjects, error) {
	keys := strings.Fields(setting)
	if len(keys) == 0 {
		return PrivateProjects{}, nil
	}
	for _, key := range keys {
		if !projectKeyPattern.MatchString(key) {
			return PrivateProjects{}, fmt.Errorf("%q is not a project key: %s", key, contracts.ProjectKeyRule)
		}
	}
	slices.Sort(keys)
	for i := 1; i < len(keys); i++ {
		if keys[i] == keys[i-1] {
			return PrivateProjects{}, fmt.Errorf("%s is named twice, and the list names each private project once", keys[i])
		}
	}
	return PrivateProjects{keys: keys}, nil
}

func (p PrivateProjects) Keys() []string {
	return slices.Clone(p.keys)
}

func (p PrivateProjects) Has(key string) bool {
	_, found := slices.BinarySearch(p.keys, key)
	return found
}
