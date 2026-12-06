package api

import (
	"fmt"
	"regexp"
	"slices"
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

// ParseRepositoryStoppers validates DISPATCH_REPOSITORY_STOPPERS against the
// declarations and includes ci-exchange even where it has no declared subject.
func ParseRepositoryStoppers(setting string, confirmers map[string]string) ([]string, error) {
	stoppers := []string{"ci-exchange"}
	seen := make(map[string]bool)
	if strings.TrimSpace(setting) != "" {
		for _, entry := range strings.Split(setting, ",") {
			name := strings.TrimSpace(entry)
			if !closingStopperName.MatchString(name) || confirmers[name] == "" || seen[name] {
				return nil, fmt.Errorf("DISPATCH_REPOSITORY_STOPPERS requires distinct declared stopper names; invalid or undeclared stopper %q", name)
			}
			seen[name] = true
			if name != "ci-exchange" {
				stoppers = append(stoppers, name)
			}
		}
	}
	slices.Sort(stoppers)
	return stoppers, nil
}

func countedClosingStopper(stopper string) bool {
	switch stopper {
	case "daemon", "broker", "session-watch", "store-fence", "ci-exchange":
		return false
	default:
		return true
	}
}

func (s *server) repositoryStopper(stopper string) bool {
	return stopper == "ci-exchange" || slices.Contains(s.deps.RepositoryStoppers, stopper)
}
