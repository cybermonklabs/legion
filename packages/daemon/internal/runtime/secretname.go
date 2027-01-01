package runtime

import (
	"regexp"
	"slices"
	"strings"
)

var secretLikeName = regexp.MustCompile(`(?i)(?:_SECRET|_TOKEN|_GRANT|_KEY|_SEED|_PASSWORD|_PASSWD|_PAT|_CREDENTIALS)(?:_FILE)?$|PRIVATE_KEY`)

func IsSecretLikeName(name string) bool { return secretLikeName.MatchString(name) }

func HoldsSecretValue(name string) bool {
	return IsSecretLikeName(name) && !strings.HasSuffix(name, "_FILE")
}

var natsSeedVariables = []string{"NATS_NKEY_SEED", "NATS_DAEMON_NKEY_SEED"}

func WithoutNATSSeeds(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(natsSeedVariables, name)
	})
}
