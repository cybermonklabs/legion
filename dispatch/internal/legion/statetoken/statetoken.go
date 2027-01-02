package statetoken

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchsettings"
)

const URLsVariable = "DISPATCH_LEGION_STATE_TOKEN_URLS"

func Parse(value string) (map[string]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	projectKey := regexp.MustCompile(contracts.ProjectKeyPattern)
	entries := strings.Split(value, ",")
	urls := make(map[string]string, len(entries))
	for i, entry := range entries {
		key, raw, found := strings.Cut(strings.TrimSpace(entry), "=")
		if !found {
			return nil, fmt.Errorf("%s entry %d of %d is not KEY=URL", URLsVariable, i+1, len(entries))
		}
		if !projectKey.MatchString(key) {
			return nil, fmt.Errorf("%s entry %d of %d names %q, which is no Dispatch project key", URLsVariable, i+1, len(entries), key)
		}
		if _, named := urls[key]; named {
			return nil, fmt.Errorf("%s names %s twice: one daemon URL is bound to each project's token", URLsVariable, key)
		}
		stateURL, refusal := dispatchsettings.StateURL(raw)
		if refusal != "" {
			return nil, fmt.Errorf("%s entry %d of %d binds %s to %q: a Legion setting's state_url %s",
				URLsVariable, i+1, len(entries), key, redact.URL(strings.TrimSpace(raw)), refusal)
		}
		urls[key] = stateURL
	}
	return urls, nil
}
