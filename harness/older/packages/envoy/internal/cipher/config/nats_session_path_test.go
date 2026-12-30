package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

func sessionPathSettings(settings map[string]string) (NATSSessionPaths, error) {
	return loadNATSSessionPaths(func(name string) string { return settings[name] })
}

func namedSessions(count int) string {
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("ses_%d", i)
	}
	return strings.Join(names, " ")
}

func TestTheSettingsOfTheSessionPaths(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		settings map[string]string
		want     NATSSessionPaths
	}{
		"unset":  {nil, NATSSessionPaths{}},
		"legacy": {map[string]string{NATSSessionProfilesVariable: "legacy", NATSNewSessionPathVariable: "legacy"}, NATSSessionPaths{Rules: sessionpath.Rules{NewSessions: sessionpath.Legacy}}},
		"offered": {map[string]string{NATSSessionProfilesVariable: "legacy,native", NATSNewSessionPathVariable: "native", NATSNativeInstallVariable: " tool 1.2.3 or later "},
			NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, Install: "tool 1.2.3 or later"}},
		"offered-to-two": {map[string]string{NATSSessionProfilesVariable: "legacy,native", NATSNativeSessionsVariable: " ses_A  ses_b "},
			NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: []string{"ses_A", "ses_b"}}}},
		"restore": {map[string]string{NATSSessionProfilesVariable: "restore"}, NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Restoring}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := sessionPathSettings(row.settings)
			require.NoError(t, err)
			require.Equal(t, row.want, got)
		})
	}
	most, err := sessionPathSettings(map[string]string{NATSNativeSessionsVariable: namedSessions(MaxNATSNativeSessions)})
	require.NoError(t, err)
	require.Len(t, most.Rules.OfferedTo, MaxNATSNativeSessions)
}

func TestTheSettingsOfTheSessionPathsRefuse(t *testing.T) {
	t.Parallel()
	for name, setting := range map[string]struct{ variable, value string }{
		"native-alone":        {NATSSessionProfilesVariable, "native"},
		"another-order":       {NATSSessionProfilesVariable, "native,legacy"},
		"no-session-id":       {NATSNativeSessionsVariable, "ses_a ses.b"},
		"too-many-sessions":   {NATSNativeSessionsVariable, namedSessions(MaxNATSNativeSessions + 1)},
		"unknown-path":        {NATSNewSessionPathVariable, "ended"},
		"two-lines":           {NATSNativeInstallVariable, "tool 1.2.3\nor later"},
		"install-line-length": {NATSNativeInstallVariable, strings.Repeat("a", maxNATSNativeInstall+1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := sessionPathSettings(map[string]string{setting.variable: setting.value})
			require.ErrorContains(t, err, setting.variable)
		})
	}
}
