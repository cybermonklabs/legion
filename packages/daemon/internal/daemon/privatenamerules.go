package daemon

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const privateNameRulesNone = "daemon: the deployment names no private-name rule file (private_name_rules_file in legion.yaml, or " +
	leakguard.RulesFileVar + " in the daemon's environment): every role's guard runs no private-name rule"

func readPrivateNameRulesFile(namedBy, path string) (string, error) {
	content, err := leakguard.ReadRulesContent(path)
	if err != nil {
		return "", fmt.Errorf("%s names %s, which %w", namedBy, path, err)
	}
	return string(content), nil
}

func compilePrivateNameRules(namedBy, path, content string) (*leakguard.RuleSet, error) {
	rules, err := leakguard.LoadRules([]byte(content))
	if err != nil {
		return nil, fmt.Errorf("%s names %s, which is no private-name rule file the guard can run: %w", namedBy, path, err)
	}
	return rules, nil
}

func logPrivateNameRules(log *slog.Logger, path string, rules *leakguard.RuleSet) {
	log.Info(fmt.Sprintf("daemon: the deployment's private-name rules are %s (sha256 %s, %d rules), handed to every launch",
		path, rules.SHA256(), rules.Count()))
}
