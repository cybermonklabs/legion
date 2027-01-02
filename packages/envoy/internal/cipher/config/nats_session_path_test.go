package config

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

func sessionPathSettings(settings map[string]string) (NATSSessionPaths, error) {
	e := validEnv()
	maps.Copy(e, settings)
	cfg, err := Load(env(e))
	return cfg.NATS.SessionPaths, err
}

func fourSessionPathSettings() map[string]string {
	return map[string]string{
		NATSSessionProfilesVariable: "legacy,native", NATSNativeSessionsVariable: "ses_a",
		NATSNewSessionPathVariable: "legacy", NATSNativeInstallVariable: "tool 1.2.3",
	}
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
		"restore":        {map[string]string{NATSSessionProfilesVariable: "restore"}, NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Restoring}}},
		"sessions-alone": {map[string]string{NATSNativeSessionsVariable: "ses_a"}, NATSSessionPaths{Rules: sessionpath.Rules{OfferedTo: []string{"ses_a"}}}},
		"new-path-alone": {map[string]string{NATSNewSessionPathVariable: "native"}, NATSSessionPaths{Rules: sessionpath.Rules{NewSessions: sessionpath.Native}}},
		"install-alone":  {map[string]string{NATSNativeInstallVariable: "tool 1.2.3"}, NATSSessionPaths{Install: "tool 1.2.3"}},
		"sends-allowed":  {map[string]string{NATSSessionSendsVariable: " allowed "}, NATSSessionPaths{SendsAllowed: true}},
		"sends-told":     {map[string]string{NATSSessionSendsVariable: "announced"}, NATSSessionPaths{SendsAllowed: true, SendsAnnounced: true}},
		"all-four":       {fourSessionPathSettings(), NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: []string{"ses_a"}, NewSessions: sessionpath.Legacy}, Install: "tool 1.2.3"}},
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
		"no-id-of-native":     {NATSNativeSessionsVariable, "ses_a ses:b"},
		"too-many-sessions":   {NATSNativeSessionsVariable, namedSessions(MaxNATSNativeSessions + 1)},
		"unknown-path":        {NATSNewSessionPathVariable, "ended"},
		"two-lines":           {NATSNativeInstallVariable, "tool 1.2.3\nor later"},
		"unknown-sends":       {NATSSessionSendsVariable, "on"},
		"install-line-length": {NATSNativeInstallVariable, strings.Repeat("a", maxNATSNativeInstall+1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := sessionPathSettings(map[string]string{setting.variable: setting.value})
			require.ErrorContains(t, err, setting.variable)
		})
	}
}

func TestTheSessionPathsStandInForNoSettingOfTheHub(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	clickHouseIssuer, err := issuer.PublicKey()
	require.NoError(t, err)
	const account = "system:serviceaccount:example-ns:example"
	load := func(settings ...map[string]string) (Config, error) {
		e := validEnv()
		e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
		for _, some := range settings {
			maps.Copy(e, some)
		}
		return Load(env(e))
	}
	for variable, value := range map[string]string{
		"BROKER_NATS_SEED_FILE":        "/run/user.seed",
		"BROKER_NATS_ISSUER_SEED_FILE": "/run/issuer.seed",
		"BROKER_NATS_XKEY_SEED_FILE":   "/run/xkey.seed",
		"BROKER_NATS_K8S_AUDIENCE":     "envoy-nats",
		"BROKER_NATS_GOOGLE_AUDIENCE":  "envoy-nats-google",
		NATSAccountVariable:            "CLIENTS",
		NATSClickHouseIssuerVariable:   clickHouseIssuer,
		NATSServicesVariable:           "edge-listener/edge-a/PRIV=" + account + " operator/-/*=" + account + "-operator",
		"BROKER_ENVOY_WAKE_TOKEN_FILE": "/run/wake-token",
	} {
		t.Run(variable, func(t *testing.T) {
			t.Parallel()
			for _, beside := range []map[string]string{nil, fourSessionPathSettings()} {
				_, err := load(beside, map[string]string{variable: value})
				require.ErrorContains(t, err, "BROKER_NATS_URLS", "beside %v", beside)
			}
		})
	}
	edge := map[string]string{NATSServicesVariable: "edge-listener/edge-a/PRIV=" + account}
	cfg, err := load(fourSessionPathSettings(), edge)
	require.NoError(t, err)
	require.Equal(t, edge[NATSServicesVariable], entryTexts(cfg.NATS.Services))
	require.Equal(t, "tool 1.2.3", cfg.NATS.SessionPaths.Install)
}

func TestThePathsThatTodaysServersLetIn(t *testing.T) {
	t.Parallel()
	const offered, native = "legacy,native", "nats://hub-c.example:4222"
	legacyAlone := []sessionpath.Path{sessionpath.Legacy}
	user, account, curve, _ := natsSeeds(t)
	for name, row := range map[string]struct {
		paths, profiles, native string
		want                    []sessionpath.Path
		refusal                 []string
	}{
		"unset":                                 {profiles: offered},
		"both":                                  {paths: " legacy,native ", profiles: offered},
		"legacy beside new servers":             {paths: "legacy", profiles: offered, native: native, want: legacyAlone},
		"legacy while native is not offered":    {paths: "legacy", want: legacyAlone},
		"legacy while the paths are restored":   {paths: "legacy", profiles: "restore", want: legacyAlone},
		"legacy while native is let in nowhere": {paths: "legacy", profiles: offered, refusal: []string{NATSSessionProfilesVariable, NATSPathsLetInVariable, NativeNATSURLsVariable}},
		"without legacy":                        {paths: "native", profiles: offered, native: native, refusal: []string{NATSPathsLetInVariable, "without legacy"}},
		"a path that nobody knows":              {paths: "legacy,other", native: native, refusal: []string{NATSPathsLetInVariable}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := validEnv()
			maps.Copy(e, map[string]string{
				"BROKER_NATS_URLS": "nats://hub-a.example:4222", "BROKER_NATS_LEGION_PROJECTS": "FIXTURE", "BROKER_NATS_LISTENER_MACHINE_IDS": "edge-a",
				"BROKER_NATS_SEED_FILE": user, "BROKER_NATS_ISSUER_SEED_FILE": account, "BROKER_NATS_XKEY_SEED_FILE": curve,
				NATSPathsLetInVariable: row.paths, NATSSessionProfilesVariable: row.profiles, NativeNATSURLsVariable: row.native,
			})
			got, err := Load(env(e))
			if row.refusal == nil {
				require.NoError(t, err)
				require.Equal(t, row.want, got.NATS.PathsLetIn)
				return
			}
			for _, part := range row.refusal {
				require.ErrorContains(t, err, part)
			}
		})
	}
	for paths, refused := range map[string]bool{"legacy": false, "native": true} {
		_, err := sessionPathSettings(map[string]string{NATSPathsLetInVariable: paths, NATSSessionProfilesVariable: offered})
		require.Equal(t, refused, err != nil, "a broker without a hub, with %s=%s: %v", NATSPathsLetInVariable, paths, err)
	}
}
