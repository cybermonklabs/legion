package checkkit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func ParseSourceRepo(raw string) (owner, name string, err error) {
	owner, name, err = refs.ParseGitHubRepo(strings.TrimSpace(raw))
	if err != nil {
		return "", "", core.Errorf(apicode.SourceInput, "repository must be owner/name, got %q", raw)
	}
	return owner, name, nil
}
