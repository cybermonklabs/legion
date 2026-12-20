package bus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natscred"
)

// The credential every bus connection presents is the one its environment names: an nkey seed, by
// file or by value with the file winning as it always has, or a service's platform token, by file
// or as this VM's Google identity token. A service token beside any other credential is refused
// naming both, since a process connects as one identity; none set is no credential. The service
// token file's path is read as it is set, so one of white space alone is a file that could not be
// read, not a setting set but empty, while white space alone as the audience is. The Google row's
// token is asked of a refused loopback port (googleidentity.MetadataHostVar), never of the
// metadata server's own name.
func TestCredentialResolution(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (googleidentity.MetadataHostVar).
	t.Setenv(googleidentity.MetadataHostVar, testport.Refused(t))
	seed, _ := testnats.User(t)
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	seedFile := write("seed", seed)
	tokenFile := write("token", "a.b.c")
	for _, row := range []struct {
		name    string
		env     map[string]string
		user    string // the CONNECT user the options give, ServiceUser for a service
		nkey    bool
		none    bool
		refuses []string
	}{
		{name: "none", env: map[string]string{}, none: true},
		{name: "a seed file", env: map[string]string{NkeySeedFileEnvVar: seedFile}, nkey: true},
		{name: "a seed", env: map[string]string{NkeySeedEnvVar: seed}, nkey: true},
		{name: "a seed file beside a seed, the file winning", env: map[string]string{NkeySeedFileEnvVar: seedFile, NkeySeedEnvVar: "not-read"}, nkey: true},
		{name: "a service token file", env: map[string]string{ServiceTokenFileEnvVar: tokenFile}, user: natscred.ServiceUser},
		{name: "a Google audience", env: map[string]string{ServiceGoogleAudienceEnvVar: "envoy-nats"}, user: natscred.ServiceUser},
		{name: "a token file beside an audience", env: map[string]string{ServiceTokenFileEnvVar: tokenFile, ServiceGoogleAudienceEnvVar: "envoy-nats"},
			refuses: []string{ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar}},
		{name: "a token file beside a seed file", env: map[string]string{ServiceTokenFileEnvVar: tokenFile, NkeySeedFileEnvVar: seedFile},
			refuses: []string{ServiceTokenFileEnvVar, NkeySeedFileEnvVar}},
		{name: "an audience beside a seed", env: map[string]string{ServiceGoogleAudienceEnvVar: "envoy-nats", NkeySeedEnvVar: seed},
			refuses: []string{ServiceGoogleAudienceEnvVar, NkeySeedEnvVar}},
		{name: "an empty token file setting", env: map[string]string{ServiceTokenFileEnvVar: ""}, refuses: []string{ServiceTokenFileEnvVar, "set but empty"}},
		{name: "a token file setting of white space alone", env: map[string]string{ServiceTokenFileEnvVar: "  "},
			refuses: []string{ServiceTokenFileEnvVar, "could not be read", "no such file or directory"}},
		{name: "a token file that is not there", env: map[string]string{ServiceTokenFileEnvVar: filepath.Join(dir, "missing")},
			refuses: []string{ServiceTokenFileEnvVar, "could not be read", "no such file or directory"}},
		{name: "an empty audience", env: map[string]string{ServiceGoogleAudienceEnvVar: " "}, refuses: []string{ServiceGoogleAudienceEnvVar, "set but empty"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			option, err := environmentCredential(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			}).option()
			if len(row.refuses) > 0 {
				require.Error(t, err)
				for _, name := range row.refuses {
					require.Contains(t, err.Error(), name)
				}
				require.NotContains(t, err.Error(), seed)
				return
			}
			require.NoError(t, err)
			if row.none {
				require.Nil(t, option)
				return
			}
			var options nats.Options
			require.NoError(t, option(&options))
			require.Equal(t, row.nkey, options.Nkey != "", "the options carry an nkey")
			if row.user != "" {
				require.NotNil(t, options.UserInfo)
				user, _ := options.UserInfo()
				require.Equal(t, row.user, user)
				require.True(t, options.IgnoreAuthErrorAbort)
			}
		})
	}
}

// CredentialName, the listener's name for the NATS user a server refused (cmd/listener,
// natsStart.refusedCredential and startFailureLine), names the user of each credential variable
// the environment sets: a seed's public key, by file or by value, trimmed, with the file winning;
// the service token file by its path as it is set, so white space around it is a file that could
// not be read; the Google identity token by its audience, trimmed; no credential where none is
// set; and an unusable credential by its refusal.
func TestCredentialNameNamesTheUserOfEachCredentialVariable(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	dir := t.TempDir()
	seedFile, tokenFile := filepath.Join(dir, "seed"), filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed+"\n"), 0o600))
	require.NoError(t, os.WriteFile(tokenFile, []byte("a.b.c"), 0o600))
	for _, row := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"none", nil, "no credential"},
		{"a seed file", map[string]string{NkeySeedFileEnvVar: seedFile}, "nkey user " + public},
		{"a seed", map[string]string{NkeySeedEnvVar: " " + seed + " "}, "nkey user " + public},
		{"a seed file beside a seed, the file winning", map[string]string{NkeySeedFileEnvVar: seedFile, NkeySeedEnvVar: "not-read"}, "nkey user " + public},
		{"a service token file", map[string]string{ServiceTokenFileEnvVar: tokenFile}, "the service token " + ServiceTokenFileEnvVar + " names (" + tokenFile + ")"},
		{"a service token file with white space before its path", map[string]string{ServiceTokenFileEnvVar: " " + tokenFile},
			"an unusable credential (natscred: " + ServiceTokenFileEnvVar + " names a service token file that could not be read: open: no such file or directory)"},
		{"a Google audience", map[string]string{ServiceGoogleAudienceEnvVar: " envoy-nats "}, "the Google identity token for the audience envoy-nats"},
		{"an empty seed file setting", map[string]string{NkeySeedFileEnvVar: ""}, "an unusable credential (" + NkeySeedFileEnvVar + " is set but empty)"},
		{"a token file beside a seed", map[string]string{ServiceTokenFileEnvVar: tokenFile, NkeySeedEnvVar: seed},
			"an unusable credential (" + ServiceTokenFileEnvVar + " and " + NkeySeedEnvVar + " are both set; a process connects to NATS as one identity, so set one)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.want, CredentialName(lookupOf(row.env)))
		})
	}
}
