package api

import (
	"fmt"
	"regexp"
	"strings"
)

var closingStopperName = regexp.MustCompile(`^[a-z0-9-]+$`)

// ParseClosingConfirmers validates DISPATCH_CLOSING_CONFIRMERS. A declaration
// authorizes one verified projected-token subject for exactly that stopper.
func ParseClosingConfirmers(setting string) (map[string]string, error) {
	confirmers := make(map[string]string)
	if strings.TrimSpace(setting) == "" {
		return confirmers, nil
	}
	for _, entry := range strings.Split(setting, ",") {
		name, subject, found := strings.Cut(strings.TrimSpace(entry), "=")
		name, subject = strings.TrimSpace(name), strings.TrimSpace(subject)
		if !found || !closingStopperName.MatchString(name) || name == "daemon" || name == "broker" || subject == "" {
			return nil, fmt.Errorf("DISPATCH_CLOSING_CONFIRMERS requires stopper=subject pairs with a lower-case stopper other than daemon or broker and a non-empty subject")
		}
		if _, duplicate := confirmers[name]; duplicate {
			return nil, fmt.Errorf("DISPATCH_CLOSING_CONFIRMERS declares stopper %q twice", name)
		}
		confirmers[name] = subject
	}
	return confirmers, nil
}
